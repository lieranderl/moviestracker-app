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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/auth"
	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/engine"
	"github.com/lieranderl/moviestracker-app/internal/events"
	"github.com/lieranderl/moviestracker-app/internal/gateway"
	"github.com/lieranderl/moviestracker-app/internal/gstinstall"
	"github.com/lieranderl/moviestracker-app/internal/handlers"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/sources"
	"github.com/lieranderl/moviestracker-app/internal/streams"
	"github.com/lieranderl/moviestracker-app/internal/torrserver"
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
	torrMgr := torrserver.NewManagerFor(effective.TorrServer)
	sup := newEngine(dataDir, torrMgr, store.State().TorrServer.Startup)
	if err := settleEngineMode(store, sup); err != nil {
		slog.Error("cannot save the engine mode", "error", err)
	}
	spEngine := seedpipe.NewEngine(effective.Seedpipe.URL, effective.Seedpipe.Token)
	// Torrents a TorrServer kept here come over once seedpipe runs.
	oldTorrents := tsimport.New(filepath.Join(dataDir, "engine", "config.db"), filepath.Join(dataDir, "torrserver-import.json"))
	spLauncher := newSeedpipe(dataDir, spEngine, oldTorrents)
	// Before an engine starts: this brings back the GStreamer of an install
	// that was cut short.
	gst := newGStreamerInstaller(dataDir, env, store, torrMgr, sup, spEngine, spLauncher)
	// One engine runs at a time: the one chosen in Sources (or MT_ENGINE).
	switch kind := effective.EngineKind(); {
	case kind == config.EngineSeedpipe && managedSeedpipe(env, store.State().Seedpipe, spLauncher):
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		if err := spLauncher.Start(ctx); err != nil {
			slog.Error("seedpipe did not start; see Settings → Sources", "error", err)
		}
		cancel()
	case kind == config.EngineTorrServer && managedEngine(env, store.State().TorrServer, sup):
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		if err := sup.Start(ctx); err != nil {
			slog.Error("TorrServer did not start; see Settings → Sources", "error", err)
		} else if dir, ok := torrServerGStreamer(gstRoot(dataDir)); ok {
			useAppGStreamer(ctx, torrMgr.Client(), sup, dir, gstRoot(dataDir))
		}
		cancel()
	}
	if effective.EngineKind() == config.EngineSeedpipe {
		url, _ := spEngine.Endpoint()
		slog.Info("sources", "jacred", effective.Sources.JacRedURL, "seedpipe", url)
	} else {
		slog.Info("sources", "jacred", effective.Sources.JacRedURL, "torrserver", torrMgr.ActiveURL())
	}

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

	// What plays, in Moviestracker and in other apps, for the dashboard.
	plays := streams.New(30 * time.Second)

	// Other apps (TorrServe, Lampa) reach TorrServer here once an admin
	// turns it on in Settings → Other apps; nothing listens until then.
	// Both ports serve the same gateway: HTTP, and HTTPS with the certificate
	// TorrServer serves (Settings → HTTPS).
	apps := gateway.New(gateway.Config{
		Store: store,
		Plays: plays,
		Upstream: func() gateway.Upstream {
			url, user, password := torrMgr.Endpoint()
			return gateway.Upstream{URL: url, User: user, Password: password}
		},
	})
	appsPort := gateway.NewPort(appsListenAddr(), apps)
	appsTLSPort := gateway.NewPort(appsTLSListenAddr(), apps).WithTLS(gateway.NewCertificates(torrMgr.CertificateFiles).Get)

	// Once a day, unless an admin turned it off, ask GitHub whether a newer
	// Moviestracker is out, to tell admins and the menu bar and tray apps.
	releases := update.New(version, platform(), update.WithEnabled(func() bool { return !store.State().Updates.Off }))
	releaseCtx, stopReleases := context.WithCancel(context.Background())
	defer stopReleases()
	go releases.Run(releaseCtx)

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
		TorrServer:        torrMgr,
		Engine:            sup,
		Seedpipe:          spEngine,
		SeedpipeLauncher:  spLauncher,
		GStreamer:         gst,
		Version:           version,
		Updates:           releases,
		Events:            problems,
		SetupCode:         setupCode,
		LANAddress:        lanAddressFrom(os.Getenv("MT_LAN_ADDRESS")),
		AppsPort:          appsPort,
		AppsTLSPort:       appsTLSPort,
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
	// no server or TorrServer is left holding the port.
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
		_ = appsPort.Close()
		_ = appsTLSPort.Close()
		// Close background stores cleanly
		server.Close()
		if gst != nil {
			gst.Close()
		}
		if sup != nil {
			_ = sup.Stop()
		}
		if spLauncher != nil {
			_ = spLauncher.Stop()
		}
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

// newEngine returns the supervisor of a managed TorrServer, or nil when no
// TorrServer program is installed. Whenever the engine (re)starts, torrMgr is
// pointed at it.
func newEngine(dataDir string, torrMgr *torrserver.Manager, startup config.EngineStartup) *engine.Supervisor {
	executable, _ := os.Executable()
	binary := engine.FindBinary(os.Getenv, executable, dataDir)
	if binary == "" {
		slog.Info("no TorrServer program found; managed mode is unavailable")
		return nil
	}
	slog.Info("TorrServer program", "path", binary)
	return engine.New(engine.Config{
		Binary:  binary,
		Dir:     filepath.Join(dataDir, "engine"),
		Options: handlers.EngineOptions(startup),
		// A managed engine is private to this machine: TorrServer's Bonjour
		// announcement of itself on the LAN is off unless the admin turns it on.
		FirstStart: func(ctx context.Context, url, user, password string) error {
			return torrserver.NewClient(url, nil, torrserver.WithBasicAuth(user, password)).
				UpdateSettings(ctx, map[string]any{"EnableBonjour": false})
		},
		OnReady: func(url, user, password string) {
			if err := torrMgr.SetEndpoint(url, user, password); err != nil {
				slog.Error("cannot use the engine address", "error", err)
			}
		},
	})
}

// newSeedpipe returns the launcher of a managed seedpipe, or nil when no
// seedpipe program is installed. Whenever seedpipe (re)starts, eng is pointed
// at it. With the HLS worker beside it, seedpipe converts MKV for browsers
// when the worker's check passes.
func newSeedpipe(dataDir string, eng *seedpipe.Engine, oldTorrents *tsimport.Importer) *seedpipe.Launcher {
	executable, _ := os.Executable()
	binary := seedpipe.FindBinary(os.Getenv, executable, dataDir)
	if binary == "" {
		slog.Info("no seedpipe program found; managed seedpipe is unavailable")
		return nil
	}
	worker := seedpipe.FindWorker(binary)
	slog.Info("seedpipe program", "path", binary, "hls_worker", worker)
	return seedpipe.NewLauncher(seedpipe.LaunchConfig{
		Binary:    binary,
		HLSWorker: worker,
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
			// An engine of its own: eng may be pointed at another seedpipe
			// meanwhile, which these torrents are not for.
			oldTorrents.Ready(seedpipe.NewEngine(url, token))
		},
	})
}

// managedSeedpipe reports whether Moviestracker should run seedpipe: chosen
// in Sources (or never chosen otherwise) with a program available, and not
// overridden by SEEDPIPE_URL.
func managedSeedpipe(env config.Env, sp config.Seedpipe, l *seedpipe.Launcher) bool {
	return l != nil && env.SeedpipeURL == "" && (sp.Mode == config.EngineManaged || sp.Mode == "")
}

// gstRoot is where the app's GStreamer downloads go.
func gstRoot(dataDir string) string { return filepath.Join(dataDir, "gstreamer") }

// torrServerGStreamer is the downloaded GStreamer TorrServer is to use: the
// macOS app's. The Windows app's holds only what seedpipe needs, and its
// TorrServer carries one of its own.
func torrServerGStreamer(root string) (string, bool) {
	dir, ok := gstinstall.InstalledIn(root)
	if !ok || gstinstall.IsWindows(dir) {
		return "", false
	}
	return dir, true
}

// gstEngine is how a GStreamer download reaches one engine: use restarts it
// with the GStreamer in dir, running reports that it converts with it, and
// stop undoes a restart that another choice of engine overtook.
type gstEngine struct {
	use     func(ctx context.Context, dir string) error
	running func(ctx context.Context) bool
	stop    func()
}

// gstEngines sends a GStreamer download to the engine Moviestracker runs.
// That may change while it downloads, so managed names it at the time:
// config.EngineTorrServer, config.EngineSeedpipe, or "" when Moviestracker
// runs none that takes the download.
type gstEngines struct {
	managed              func() string
	torrServer, seedpipe gstEngine
}

func (e gstEngines) target(name string) gstEngine {
	switch name {
	case config.EngineSeedpipe:
		return e.seedpipe
	case config.EngineTorrServer:
		return e.torrServer
	}
	return gstEngine{}
}

// use gives dir to the engine in use, and to the one chosen meanwhile when
// that changed: GStreamer's first load can take minutes.
func (e gstEngines) use(ctx context.Context, dir string) error {
	for {
		name := e.managed()
		t := e.target(name)
		if t.use == nil {
			return gstinstall.ErrNoEngine
		}
		if err := t.use(ctx, dir); e.managed() == name || ctx.Err() != nil {
			return err
		}
		// Sources stopped this engine when the other was chosen, but a
		// restart under way then went on.
		if t.stop != nil {
			t.stop()
		}
	}
}

func (e gstEngines) running(ctx context.Context) bool {
	t := e.target(e.managed())
	return t.running == nil || t.running(ctx)
}

// newGStreamerInstaller lets admins download GStreamer from the web pages:
// in the macOS app when Moviestracker runs TorrServer or seedpipe, with the
// bundle's install-gstreamer.sh (MT_GSTREAMER_SCRIPT overrides it, for
// development); in the Windows app when it runs seedpipe with its HLS worker,
// from GStreamer's own packages (that TorrServer carries a GStreamer). The
// download goes to the engine in use: TorrServer is pointed at it, seedpipe
// restarts so its HLS worker's check finds it.
func newGStreamerInstaller(dataDir string, env config.Env, store *config.Store, torrMgr *torrserver.Manager, sup *engine.Supervisor, spEngine *seedpipe.Engine, spLauncher *seedpipe.Launcher) *gstinstall.Installer {
	var install func(use func(context.Context, string) error, check gstinstall.Option) *gstinstall.Installer
	root := gstRoot(dataDir)
	switch {
	case runtime.GOOS == "darwin" && (sup != nil || spLauncher != nil):
		script := gstreamerScript()
		if script == "" {
			return nil
		}
		install = func(use func(context.Context, string) error, check gstinstall.Option) *gstinstall.Installer {
			return gstinstall.New(script, root, use, check)
		}
	case runtime.GOOS == "windows" && runtime.GOARCH == "amd64" && spLauncher != nil && spLauncher.HasWorker():
		sup = nil
		install = func(use func(context.Context, string) error, check gstinstall.Option) *gstinstall.Installer {
			return gstinstall.NewFromPackages(gstinstall.WindowsRelease(), root, use, check)
		}
	default:
		return nil
	}
	slog.Info("GStreamer can be downloaded from Settings → Sources")
	engines := newGSTEngines(root, env, store, torrMgr, sup, spEngine, spLauncher)
	return install(engines.use, gstinstall.WithCheck(engines.running, time.Second, 90*time.Second))
}

// newGSTEngines are the engines a download in root goes to: sup's TorrServer
// and spLauncher's seedpipe, either nil when it takes none.
func newGSTEngines(root string, env config.Env, store *config.Store, torrMgr *torrserver.Manager, sup *engine.Supervisor, spEngine *seedpipe.Engine, spLauncher *seedpipe.Launcher) gstEngines {
	var e gstEngines
	e.managed = func() string {
		st := store.State()
		switch kind := env.Apply(st).EngineKind(); {
		case kind == config.EngineSeedpipe && managedSeedpipe(env, st.Seedpipe, spLauncher),
			kind == config.EngineTorrServer && managedEngine(env, st.TorrServer, sup):
			return kind
		}
		return ""
	}
	if sup != nil {
		e.torrServer = gstEngine{
			use: func(ctx context.Context, dir string) error {
				useAppGStreamer(ctx, torrMgr.Client(), sup, dir, root)
				return nil
			},
			// Ready only once the restarted TorrServer runs with GStreamer.
			running: func(ctx context.Context) bool {
				ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				echo, err := torrMgr.Client().Echo(ctx)
				return err == nil && echo.GSTAvailable
			},
			stop: func() {
				_ = sup.Stop()
				if st := store.State(); !managedEngine(env, st.TorrServer, sup) {
					ts := env.Apply(st).TorrServer
					_ = torrMgr.SetEndpoint(ts.URL, ts.User, ts.Password)
				}
			},
		}
	}
	if spLauncher != nil {
		e.seedpipe = gstEngine{
			// The launcher reads the GStreamer at each start (StartEnv). Its
			// first load is slow (a minute on a Mac that checks each new
			// library), longer than the check at start allows: wait for it.
			use: func(ctx context.Context, _ string) error {
				if err := spLauncher.PrepareWorker(ctx, 3*time.Minute); err != nil {
					return err
				}
				if e.managed() != config.EngineSeedpipe {
					return nil // another was chosen meanwhile, and this seedpipe stopped
				}
				slog.Info("seedpipe restarts with the downloaded GStreamer")
				return spLauncher.Restart(ctx)
			},
			// Ready only once seedpipe's HLS worker passed its check.
			running: func(ctx context.Context) bool {
				ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				info, err := spEngine.Info(ctx)
				return err == nil && info.HLS.Available
			},
			stop: func() {
				_ = spLauncher.Stop()
				if st := store.State(); !managedSeedpipe(env, st.Seedpipe, spLauncher) {
					sp := env.Apply(st).Seedpipe
					_ = spEngine.SetEndpoint(sp.URL, sp.Token)
				}
			},
		}
	}
	return e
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

// useAppGStreamer points the managed TorrServer at dir, a GStreamer the
// macOS app downloaded under root, and restarts it once so it loads it.
func useAppGStreamer(ctx context.Context, client *torrserver.Client, sup *engine.Supervisor, dir, root string) {
	changed, err := client.UseAppGStreamer(ctx, dir, root)
	if err != nil {
		slog.Warn("cannot point TorrServer at the downloaded GStreamer", "error", err)
		return
	}
	if !changed {
		return
	}
	slog.Info("TorrServer uses the downloaded GStreamer; restarting it", "dir", dir)
	if err := sup.Restart(ctx); err != nil {
		slog.Error("TorrServer did not restart", "error", err)
	}
}

// settleEngineMode saves the engine mode on the first start, so installing a
// TorrServer program later never switches an install away from the
// TorrServer (and torrent list) it already uses.
func settleEngineMode(store *config.Store, sup *engine.Supervisor) error {
	if store.State().TorrServer.Mode != "" {
		return nil
	}
	// An install with accounts predates engine modes and used the TorrServer
	// at its URL; only a fresh install starts with the managed engine.
	mode := config.EngineExternal
	if sup != nil && len(store.State().Users) == 0 {
		mode = config.EngineManaged
	}
	return store.Update(func(st *config.State) error {
		st.TorrServer.Mode = mode
		return nil
	})
}

// managedEngine reports whether Moviestracker should run TorrServer: chosen
// in Sources with a program available, and not overridden by TORRSERVER_URL.
func managedEngine(env config.Env, ts config.TorrServer, sup *engine.Supervisor) bool {
	return sup != nil && env.TorrServerURL == "" && ts.Mode == config.EngineManaged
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

// defaultAppsListen is where other apps find TorrServer: 8090 is the port
// TorrServe and Lampa suggest.
const defaultAppsListen = ":8090"

// appsListenAddr is MT_TORRSERVER_LISTEN (host:port), else :8090.
func appsListenAddr() string {
	if addr := strings.TrimSpace(os.Getenv("MT_TORRSERVER_LISTEN")); addr != "" {
		return addr
	}
	return defaultAppsListen
}

// defaultAppsTLSListen is where other apps find TorrServer over HTTPS: 8091,
// TorrServer's own HTTPS port.
const defaultAppsTLSListen = ":8091"

// appsTLSListenAddr is MT_TORRSERVER_TLS_LISTEN (host:port), else :8091.
func appsTLSListenAddr() string {
	if addr := strings.TrimSpace(os.Getenv("MT_TORRSERVER_TLS_LISTEN")); addr != "" {
		return addr
	}
	return defaultAppsTLSListen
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
