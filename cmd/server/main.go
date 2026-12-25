package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/auth"
	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/events"
	"github.com/lieranderl/moviestracker-app/internal/gstinstall"
	"github.com/lieranderl/moviestracker-app/internal/handlers"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/sources"
	"github.com/lieranderl/moviestracker-app/internal/spupdate"
	"github.com/lieranderl/moviestracker-app/internal/streams"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/tsimport"
	"github.com/lieranderl/moviestracker-app/internal/update"
)

// version is set by release builds: -ldflags "-X main.version=v1.2.3".
var version = "dev"

// sharedTMDBKey is the TMDB key release builds carry (set with -ldflags by
// scripts/macapp.sh, scripts/winapp.sh and the Dockerfile), used when there is
// no other key.
var sharedTMDBKey string

// sharedJacRedKey is Moviestracker's jacred.su project key (unlimited
// searches), carried by release builds like sharedTMDBKey and used for
// jacred.su when there is no other key.
var sharedJacRedKey string

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-version") {
		fmt.Println("moviestracker " + version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--health" {
		if err := checkHealth(listenAddr()); err != nil {
			fmt.Fprintln(os.Stderr, "unhealthy:", err)
			os.Exit(1)
		}
		return
	}
	// Initialize structured logging via slog
	// The recorder keeps the latest warnings and errors for the dashboard.
	problems := events.NewRecorder(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}), 50)
	logger := slog.New(problems)
	slog.SetDefault(logger)

	// Load local .env if present
	loadDotEnv()

	dataDir, err := resolveDataDir()
	if err != nil {
		slog.Error("no data directory", "error", err)
		os.Exit(1)
	}
	store, err := config.Open(dataDir)
	if err != nil {
		slog.Error("cannot open the data directory", "dir", dataDir, "error", err)
		os.Exit(1)
	}
	if err := checkWritable(dataDir); err != nil {
		slog.Error("cannot write to the data directory", "error", err)
		os.Exit(1)
	}
	slog.Info("data directory", "dir", dataDir)

	// Plain HTTP on the LAN is the default; turn Secure cookies and HSTS on
	// only behind TLS (a reverse proxy or your own certificate).
	secureCookies := envBool("MT_SECURE_COOKIES", false)
	accounts := auth.NewAccounts(store)
	sessions := auth.NewSessionManager(1024, rand.Reader, auth.WithStore(store, accounts.Lookup))

	env := config.EnvFrom(os.Getenv)
	env.SharedTMDBKey = sharedTMDBKey
	env.SharedJacRedKey = sharedJacRedKey
	effective := env.Apply(store.State())
	connector := sources.Connector{Health: sources.NewHealth(), JacRedFallbackURL: "https://jac.red"} // #nosec G101 -- a public service URL, not a credential
	clients := connector.Connect(effective.Sources)
	if clients.Catalog == nil {
		slog.Warn("no TMDB key yet; add one in Settings → Sources")
	}
	// seedpipe is the only engine: tell an admin coming from TorrServer what
	// that changed.
	sayTorrServerIsGone(slog.Default(), store.Legacy(), os.Getenv)
	spEngine := seedpipe.NewEngine(effective.Seedpipe.URL, effective.Seedpipe.Token)
	// Torrents a TorrServer kept here come over once seedpipe runs. A
	// TorrServer an earlier run left behind would keep its database locked.
	oldTorrents := tsimport.New(filepath.Join(dataDir, "engine", "config.db"), filepath.Join(dataDir, "torrserver-import.json"))
	for _, base := range leftoverTorrServerURLs(filepath.Join(dataDir, "engine")) {
		stopLeftoverTorrServer(context.Background(), filepath.Join(dataDir, "engine"), base, 10*time.Second)
	}
	spLauncher := newSeedpipe(dataDir, spEngine, oldTorrents)
	spUpdates := newSeedpipeUpdater(dataDir, env, store, spLauncher)
	// Before seedpipe starts: this brings back the GStreamer of an install
	// that was cut short.
	gst := newGStreamerInstaller(dataDir, env, store, spEngine, spLauncher)
	startSeedpipe(env, store.State().Seedpipe, spLauncher)
	url, _ := spEngine.Endpoint()
	slog.Info("sources", "jacred", effective.Sources.JacRedURL, "seedpipe", url)

	// Until the first admin exists, another device needs this code to create
	// it; a browser on this machine does not.
	var setupCode string
	if accounts.NeedsSetup() {
		if setupCode, err = newSetupCode(rand.Reader); err != nil {
			slog.Error("cannot make a setup code; set up from a browser on this machine", "error", err)
		} else {
			slog.Info("setup: open Moviestracker on this machine, or enter this setup code on another device", "setup_code", setupCode)
		}
	}

	// What plays in Moviestracker, for the dashboard.
	plays := streams.New(30 * time.Second)

	// Once a day, unless an admin turned it off, ask GitHub whether a newer
	// Moviestracker is out, to tell admins and the menu bar and tray apps.
	releases := update.New(version, platform(), update.WithEnabled(func() bool { return !store.State().Updates.Off }))
	releaseCtx, stopReleases := context.WithCancel(context.Background())
	defer stopReleases()
	go releases.Run(releaseCtx)
	go spUpdates.Run(releaseCtx)

	server, err := handlers.NewServer(handlers.Config{
		Sessions:          sessions,
		Plays:             plays,
		Accounts:          accounts,
		Store:             store,
		Env:               env,
		Connector:         connector,
		SecureCookies:     secureCookies,
		MaxSSEStreams:     128,
		LoginAttempts:     10,
		LoginWindow:       time.Minute,
		LoginClientKeys:   4096,
		TrustedProxyCIDRs: envList("TRUSTED_PROXY_CIDRS"),
		CatalogTimeout:    8 * time.Second,
		TMDB:              clients.Catalog,
		Details:           clients.Details,
		Torrents:          clients.Torrents,
		IMDb:              clients.IMDb,
		Seedpipe:          spEngine,
		SeedpipeLauncher:  spLauncher,
		SeedpipeUpdates:   spUpdates,
		GStreamer:         gst,
		Version:           version,
		Updates:           releases,
		Events:            problems,
		SetupCode:         setupCode,
		LANAddress:        lanAddressFrom(os.Getenv("MT_LAN_ADDRESS")),
	})
	if err != nil {
		slog.Error("server configuration failed", "error", err)
		os.Exit(1)
	}

	go oldTorrents.Run(releaseCtx, server.RenumberFiles)

	// Stack middleware: Panic recovery (outermost) -> Security headers ->
	// Request logging -> Host allowlist (DNS rebinding) -> Router
	hosts := hostNames()
	handler := handlers.RecoveryMiddleware(handlers.SecurityHeadersMiddleware(secureCookies,
		handlers.LoggingMiddleware(handlers.HostAllowlistMiddleware(hosts, server))))

	addr := listenAddr()
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MB header protection
	}
	// SSE streams never go idle, so Shutdown would wait out its grace period
	// on them; closing the server ends them as soon as shutdown begins.
	httpServer.RegisterOnShutdown(server.Close)

	// Server run context for graceful shutdown
	serverCtx, serverStopCtx := context.WithCancel(context.Background())

	// Listen for OS interrupt signals
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)

	// Started by the macOS app: stop when it is gone (force-quit, crash), so
	// no server or seedpipe is left holding the port.
	if pid, err := strconv.Atoi(os.Getenv("MT_PARENT_PID")); err == nil && pid > 1 {
		go func() {
			<-parentGone(pid, 2*time.Second)
			slog.Info("the app that started Moviestracker is gone")
			sigChan <- syscall.SIGTERM
		}()
	}
	// Started by the Windows tray app, which holds our input open: Windows
	// has no signals to stop a program with, and the input also closes when
	// the app is killed.
	if envBool("MT_STOP_WITH_STDIN", false) {
		go func() {
			<-inputClosed(os.Stdin)
			slog.Info("the app that started Moviestracker closed its input")
			sigChan <- syscall.SIGTERM
		}()
	}

	go func() {
		<-sigChan
		slog.Info("received shutdown signal, stopping server gracefully...")
		signal.Stop(sigChan)

		// Shutdown signal with grace period
		shutdownCtx, shutdownCancel := context.WithTimeout(serverCtx, 10*time.Second)
		defer shutdownCancel()

		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			slog.Error("http server shutdown failed", "error", err)
		}

		stopReleases()
		// Close background stores cleanly
		server.Close()
		if gst != nil {
			gst.Close()
		}
		// In this order an update under way goes back to the seedpipe of
		// before without starting it.
		spUpdates.Cancel()
		_ = spLauncher.Stop()
		spUpdates.Close()
		serverStopCtx()
	}()

	fmt.Printf("\n🎬 Moviestracker running at http://localhost%s\n", portSuffix(addr))
	if accounts.NeedsSetup() {
		fmt.Println("   First run: open it in a browser to create the administrator account.")
	}
	fmt.Println()
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server listen error", "error", err)
		os.Exit(1)
	}

	<-serverCtx.Done()
	slog.Info("server stopped cleanly")
}

// platform is how Moviestracker is released for this system: the Mac app,
// the Windows installer, or on Linux the Docker image.
func platform() update.Platform {
	switch runtime.GOOS {
	case "darwin":
		return update.Mac
	case "windows":
		return update.Windows
	}
	return update.Docker
}

// newSeedpipe returns the launcher of a managed seedpipe, without a program
// when none is installed yet. Whenever seedpipe (re)starts, eng is pointed
// at it. With the HLS worker beside it, seedpipe converts MKV for browsers
// when the worker's check passes.
func newSeedpipe(dataDir string, eng *seedpipe.Engine, oldTorrents importer) *seedpipe.Launcher {
	executable, _ := os.Executable()
	program := seedpipeProgram(os.Getenv, executable, dataDir)
	if program.Binary == "" {
		slog.Info("no seedpipe program found; an administrator can install one in Settings → Sources")
	} else {
		slog.Info("seedpipe program", "path", program.Binary, "hls_worker", program.Worker,
			"version", program.Version, "downloaded", downloaded(program, dataDir), "override", program.Override)
	}
	return seedpipe.NewLauncher(seedpipe.LaunchConfig{
		Binary:    program.Binary,
		HLSWorker: program.Worker,
		Version:   program.Version,
		Override:  program.Override,
		// The HLS worker uses the GStreamer the app downloaded, even since
		// start, or else the one its own installer put on the computer (on
		// Windows, the official MSVC runtime's bin added to PATH).
		StartEnv: func() []string {
			if dir, ok := gstinstall.InstalledIn(gstRoot(dataDir)); ok {
				return seedpipe.GStreamerEnv(dir, os.Getenv)
			}
			if runtime.GOOS == "windows" {
				return seedpipe.SystemGStreamerEnv(os.Getenv)
			}
			return nil
		},
		Dir: filepath.Join(dataDir, "seedpipe"),
		OnReady: func(url, token string) {
			if err := eng.SetEndpoint(url, token); err != nil {
				slog.Error("cannot use the seedpipe address", "error", err)
			}
		},
		OnSettled: func(url, token string) {
			// An engine of its own: eng may be pointed at another seedpipe
			// meanwhile, which these torrents are not for.
			oldTorrents.Ready(seedpipe.NewEngine(url, token))
		},
	})
}

// seedpipeProgram is the seedpipe to run (seedpipe.Choose). A version still
// pending was being switched to when Moviestracker stopped, so the state of
// before is put back and it is marked bad first, not to be run again. Until
// the state is back no seedpipe runs, MT_SEEDPIPE_BIN aside: the previous
// version must not run on the new one's state, or on none. The version stays
// pending, so the next start tries again.
func seedpipeProgram(getenv func(string) string, executable, dataDir string) seedpipe.Program {
	if v := seedpipe.Pending(dataDir); v != "" {
		if err := seedpipe.MarkBad(dataDir, v, "interrupted"); err != nil {
			slog.Warn("cannot mark the interrupted seedpipe version bad", "version", v, "error", err)
		}
		if err := seedpipe.RecoverInterruptedSwitch(filepath.Join(dataDir, "seedpipe")); err != nil {
			slog.Error("cannot put back the seedpipe state of before the interrupted switch; seedpipe does not start", "version", v, "error", err)
			if p := seedpipe.Choose(getenv, executable, dataDir); p.Override {
				return p
			}
			return seedpipe.Program{}
		}
		if bad, err := seedpipe.BadVersions(dataDir); err == nil && bad[v] != "" {
			if err := seedpipe.ClearPending(dataDir); err != nil {
				slog.Warn("cannot clear the pending seedpipe version", "version", v, "error", err)
			}
		}
	}
	return seedpipe.Choose(getenv, executable, dataDir)
}

// downloaded reports whether p is a seedpipe the app downloaded, in
// <dataDir>/seedpipe/bin/<version>/, rather than the one it came with.
func downloaded(p seedpipe.Program, dataDir string) bool {
	bin, err := filepath.Abs(filepath.Join(dataDir, "seedpipe", "bin"))
	return err == nil && p.Version != "" && filepath.Dir(p.Binary) == filepath.Join(bin, p.Version)
}

// importer takes the torrents of the TorrServer that ran here, once
// seedpipe answers (tsimport.Importer).
type importer interface {
	Ready(library tsimport.Library)
}

// managedSeedpipe reports whether Moviestracker should run seedpipe: a
// program is available, and no seedpipe of the admin's own is saved in
// Sources or set by SEEDPIPE_URL.
func managedSeedpipe(env config.Env, sp config.Seedpipe, l *seedpipe.Launcher) bool {
	return l.Available() && managedChosen(env, sp)
}

// managedChosen reports whether the settings leave seedpipe to
// Moviestracker, whether or not there is one to run yet.
func managedChosen(env config.Env, sp config.Seedpipe) bool {
	return env.SeedpipeURL == "" && (sp.Mode == config.EngineManaged || sp.Mode == "")
}

// newSeedpipeUpdater installs seedpipe's own releases for l when an
// administrator asks, and looks for them once a day unless one turned that
// off.
func newSeedpipeUpdater(dataDir string, env config.Env, store *config.Store, l *seedpipe.Launcher) *spupdate.Updater {
	return spupdate.New(spupdate.Config{
		DataDir:  dataDir,
		Launcher: l,
		Managed:  func() bool { return managedChosen(env, store.State().Seedpipe) },
		Enabled:  func() bool { return !store.State().Updates.Off },
		Library: func(ctx context.Context) (int, error) {
			return torrentsKept(ctx, seedpipe.NewEngine(l.Endpoint()))
		},
	})
}

// torrentsKept counts the torrents a restart of seedpipe keeps: not magnets
// whose info has not come, or that failed for want of it.
func torrentsKept(ctx context.Context, engine *seedpipe.Engine) (int, error) {
	list, err := engine.List(ctx)
	return len(slices.DeleteFunc(list, func(t torrents.Torrent) bool {
		return t.GettingInfo() || t.State == torrents.StateFailed
	})), err
}

// startSeedpipe starts the seedpipe Moviestracker runs, if it runs one, and
// reports whether it did.
func startSeedpipe(env config.Env, sp config.Seedpipe, l *seedpipe.Launcher) bool {
	if !managedSeedpipe(env, sp, l) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := l.Start(ctx); err != nil {
		slog.Error("seedpipe did not start; see Settings → Sources", "error", err)
		return false
	}
	return true
}

// gstRoot is where the app's GStreamer downloads go.
func gstRoot(dataDir string) string { return filepath.Join(dataDir, "gstreamer") }

// gstEngine is how a GStreamer download reaches the seedpipe Moviestracker
// runs: managed reports whether it runs one, use restarts it with the
// GStreamer in dir, running reports that it converts with it, and stop
// undoes a restart that the choice of an external seedpipe overtook.
type gstEngine struct {
	managed func() bool
	start   func(ctx context.Context, dir string) error
	ready   func(ctx context.Context) bool
	stop    func()
}

// use gives dir to the seedpipe Moviestracker runs: GStreamer's first load
// can take minutes, and an external seedpipe may be chosen meanwhile.
func (e gstEngine) use(ctx context.Context, dir string) error {
	if !e.managed() {
		return gstinstall.ErrNoEngine
	}
	err := e.start(ctx, dir)
	if e.managed() || ctx.Err() != nil {
		return err
	}
	// Sources stopped seedpipe when an external one was chosen, but a
	// restart under way then went on.
	if e.stop != nil {
		e.stop()
	}
	return gstinstall.ErrNoEngine
}

func (e gstEngine) running(ctx context.Context) bool {
	return !e.managed() || e.ready == nil || e.ready(ctx)
}

// newGStreamerInstaller lets admins download GStreamer from the web pages
// for seedpipe's HLS worker, which converts MKV for browsers: in the macOS
// app with the bundle's install-gstreamer.sh (MT_GSTREAMER_SCRIPT overrides
// it, for development), in the Windows app from GStreamer's own packages.
// seedpipe restarts so its HLS worker's check finds it.
func newGStreamerInstaller(dataDir string, env config.Env, store *config.Store, spEngine *seedpipe.Engine, spLauncher *seedpipe.Launcher) *gstinstall.Installer {
	// Without a worker there is nothing to give it to, but a seedpipe
	// installed later has one.
	if spLauncher.Available() && !spLauncher.HasWorker() {
		return nil
	}
	var install func(use func(context.Context, string) error, check gstinstall.Option) *gstinstall.Installer
	root := gstRoot(dataDir)
	switch {
	case runtime.GOOS == "darwin":
		script := gstreamerScript()
		if script == "" {
			return nil
		}
		install = func(use func(context.Context, string) error, check gstinstall.Option) *gstinstall.Installer {
			return gstinstall.New(script, root, use, check)
		}
	case runtime.GOOS == "windows" && runtime.GOARCH == "amd64":
		install = func(use func(context.Context, string) error, check gstinstall.Option) *gstinstall.Installer {
			return gstinstall.NewFromPackages(gstinstall.WindowsRelease(), root, use, check)
		}
	default:
		return nil
	}
	slog.Info("GStreamer can be downloaded from Settings → Sources")
	e := newGSTEngine(env, store, spEngine, spLauncher)
	return install(e.use, gstinstall.WithCheck(e.running, time.Second, 90*time.Second))
}

// newGSTEngine is how a download reaches spLauncher's seedpipe.
func newGSTEngine(env config.Env, store *config.Store, spEngine *seedpipe.Engine, spLauncher *seedpipe.Launcher) gstEngine {
	managed := func() bool { return managedSeedpipe(env, store.State().Seedpipe, spLauncher) }
	return gstEngine{
		managed: managed,
		// The launcher reads the GStreamer at each start (StartEnv). Its
		// first load is slow (a minute on a Mac that checks each new
		// library), longer than the check at start allows: wait for it.
		start: func(ctx context.Context, _ string) error {
			if err := spLauncher.PrepareWorker(ctx, 3*time.Minute); err != nil {
				return err
			}
			if !managed() {
				return nil // an external seedpipe was chosen meanwhile, and this one stopped
			}
			slog.Info("seedpipe restarts with the downloaded GStreamer")
			return spLauncher.Restart(ctx)
		},
		// Ready only once seedpipe's HLS worker passed its check.
		ready: func(ctx context.Context) bool {
			ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			info, err := spEngine.Info(ctx)
			return err == nil && info.HLS.Available
		},
		stop: func() {
			_ = spLauncher.Stop()
			if !managed() {
				sp := env.Apply(store.State()).Seedpipe
				_ = spEngine.SetEndpoint(sp.URL, sp.Token)
			}
		},
	}
}

// gstreamerScript is the macOS app's install-gstreamer.sh, or "" when there
// is none to run.
func gstreamerScript() string {
	script := strings.TrimSpace(os.Getenv("MT_GSTREAMER_SCRIPT"))
	if script == "" {
		exe, err := os.Executable()
		if err != nil {
			return ""
		}
		script = filepath.Join(filepath.Dir(exe), "..", "Resources", "install-gstreamer.sh")
	}
	// #nosec G703 -- the app bundle's own script, or the operator's MT_GSTREAMER_SCRIPT
	if info, err := os.Stat(script); err != nil || info.Mode().Perm()&0o111 == 0 {
		return ""
	}
	return script
}

// setupCodeAlphabet leaves out 0/O and 1/I/L, which are easy to mistype.
const setupCodeAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"

// newSetupCode returns a random XXXX-XXXX code from entropy.
func newSetupCode(entropy io.Reader) (string, error) {
	size := big.NewInt(int64(len(setupCodeAlphabet)))
	code := make([]byte, 0, 9)
	for i := range 8 {
		if i == 4 {
			code = append(code, '-')
		}
		n, err := rand.Int(entropy, size)
		if err != nil {
			return "", fmt.Errorf("setup code: %w", err)
		}
		code = append(code, setupCodeAlphabet[n.Int64()])
	}
	return string(code), nil
}

// defaultListen serves the whole LAN (TVs, phones) on port 8095; every page
// requires signing in.
const defaultListen = ":8095"

// listenAddr is MT_LISTEN (host:port), else :PORT for development tools, else :8095.
func listenAddr() string {
	if addr := strings.TrimSpace(os.Getenv("MT_LISTEN")); addr != "" {
		return addr
	}
	if port := strings.TrimSpace(os.Getenv("PORT")); port != "" {
		return ":" + port
	}
	return defaultListen
}

// checkWritable makes sure this user can write to dir, and says how to fix
// it otherwise (a folder mounted into the container belongs to someone else).
func checkWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".write-check-*")
	if err != nil {
		uid, gid := os.Getuid(), os.Getgid()
		return fmt.Errorf("%s is not writable by uid %d: give it to that user (chown -R %d:%d %s) or run Moviestracker as its owner: %w",
			dir, uid, uid, gid, dir, err)
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

// lanAddressFrom reads MT_LAN_ADDRESS, the address TVs and phones use to
// reach this machine in links made while it is opened as localhost: empty
// finds it (nil), "off" keeps localhost (the container image: its own
// address is not the host's), anything else is that address.
func lanAddressFrom(value string) func() string {
	value = strings.TrimSpace(value)
	switch value {
	case "":
		return nil
	case "off":
		return func() string { return "" }
	default:
		return func() string { return value }
	}
}

// checkHealth asks the server listening on listen (MT_LISTEN) for /healthz,
// from this machine: the container health check.
func checkHealth(listen string) error {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	if host == "" || net.ParseIP(host).IsUnspecified() {
		host = "127.0.0.1"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(string(body), "ok") {
		return fmt.Errorf("/healthz answered %d %q", resp.StatusCode, body)
	}
	return nil
}

// portSuffix returns the ":port" part of a listen address.
func portSuffix(addr string) string {
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		return addr[i:]
	}
	return ""
}

// resolveDataDir is MT_DATA_DIR, else "moviestracker" in the user's config
// directory (~/Library/Application Support on macOS, ~/.config on Linux).
func resolveDataDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("MT_DATA_DIR")); dir != "" {
		return dir, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("set MT_DATA_DIR: %w", err)
	}
	return filepath.Join(base, "moviestracker"), nil
}

// hostNames are the hostnames the server answers to besides IP addresses and
// localhost: MT_HOSTNAMES plus this machine's name and its .local mDNS name.
func hostNames() []string {
	names := envList("MT_HOSTNAMES")
	if host, err := os.Hostname(); err == nil && host != "" {
		host = strings.TrimSuffix(host, ".local")
		names = append(names, host, host+".local")
	}
	return names
}

func envBool(name string, defaultValue bool) bool {
	value, ok := os.LookupEnv(name)
	if !ok || value == "" {
		return defaultValue
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		slog.Warn("invalid boolean environment value; using default", "name", name, "default", defaultValue)
		return defaultValue
	}
	return parsed
}

func envList(name string) []string {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	values := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			values = append(values, part)
		}
	}
	return values
}

func loadDotEnv() {
	const envFile = ".env"
	file, err := os.Open(envFile)
	if err != nil {
		return // File does not exist or unreadable, ignore
	}
	defer func() { _ = file.Close() }()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		val = strings.Trim(val, `"'`)
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
}

// inputClosed is closed when in reaches its end (or fails): the program
// that holds its other end has closed it or is gone.
func inputClosed(in io.Reader) <-chan struct{} {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_, _ = io.Copy(io.Discard, in)
	}()
	return closed
}

// parentGone is closed once this process's parent is no longer pid: the
// parent exited and the process was handed to launchd or init.
func parentGone(pid int, every time.Duration) <-chan struct{} {
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		for os.Getppid() == pid {
			time.Sleep(every)
		}
	}()
	return gone
}
