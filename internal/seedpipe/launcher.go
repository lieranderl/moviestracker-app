package seedpipe

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/childproc"
)

// DefaultPort is where a managed seedpipe listens unless that port is taken.
// It is not seedpipe's own 7373, so a seedpipe the user runs keeps it.
const DefaultPort = 18093

// State is what a managed seedpipe is doing.
type State string

// Launcher states.
const (
	Stopped    State = "stopped"
	Starting   State = "starting"
	Running    State = "running"
	Restarting State = "restarting"
)

// LaunchConfig describes the seedpipe to run.
type LaunchConfig struct {
	// Binary is the seedpipe program, "" when there is none yet.
	Binary string
	// Version is the version of Binary when it is known ("" otherwise).
	Version string
	// Override tells that MT_SEEDPIPE_BIN chose Binary.
	Override bool
	// Dir holds everything of this seedpipe: its token, config, state and
	// logs (<data>/seedpipe).
	Dir string
	// Port is the preferred loopback port (DefaultPort when zero).
	Port int
	// Env is added to seedpipe's environment.
	Env []string
	// StartEnv, when set, is added after Env at each start, for what can
	// change while Moviestracker runs (a GStreamer downloaded since).
	StartEnv func() []string
	// HLSWorker is the seedpipe-hls-worker program ("" for none). seedpipe
	// converts to HLS with it when its check passes at Start.
	HLSWorker string
	// WorkerWait bounds how long a start waits for the worker's check (15s
	// when zero). A slower check goes on while seedpipe runs without HLS,
	// and seedpipe restarts with the worker once it passes.
	WorkerWait time.Duration
	// ReadyTimeout bounds how long a start may take (30s when zero).
	ReadyTimeout time.Duration
	// MinBackoff and MaxBackoff bound the wait before a crashed seedpipe is
	// restarted; the wait doubles after every crash (1s and 60s when zero).
	MinBackoff, MaxBackoff time.Duration
	// OnReady is called whenever seedpipe (re)starts and answers, with its
	// address and token.
	OnReady func(url, token string)
	// OnSettled is called after OnReady, but for a version a Switch tries
	// only once it is kept: what is written to seedpipe before could be
	// rolled back.
	OnSettled func(url, token string)
}

// LaunchStatus is a snapshot of a managed seedpipe.
type LaunchStatus struct {
	State     State
	Version   string
	PID       int
	Port      int
	Restarts  int
	LastError string
	StartedAt time.Time
}

// Launcher starts, watches and stops one seedpipe, bound to loopback behind
// a generated token. It is safe for concurrent use.
type Launcher struct {
	cfg  LaunchConfig
	http *http.Client

	// op lets one Start, Stop, Restart or Switch work at a time.
	op sync.Mutex

	mu       sync.Mutex
	program  Program // the seedpipe and worker to run; a Switch changes it
	token    string
	status   LaunchStatus
	run      *run
	starting *startJob // a Start under way: one at a time, and Stop ends it
	stops    uint64    // how many times Stop was called: a Switch it came during gives up
	// endSwitch ends the context of a Switch under way, or is nil.
	endSwitch context.CancelFunc
	trial     bool   // a Switch tries a version it may roll back
	webHLS    string // the --web-hls flag the last worker check allowed, or ""
}

// startJob is a Start under way: Stop closes cancel and waits for done.
type startJob struct {
	cancel, done chan struct{}
}

type run struct {
	cmd    *exec.Cmd
	port   int
	exited chan struct{}
	stop   chan struct{}
	done   chan struct{}
	check  *workerCheck // a worker check that seedpipe runs without; nil when none
}

// NewLauncher returns a stopped launcher for cfg.
func NewLauncher(cfg LaunchConfig) *Launcher {
	if cfg.Port == 0 {
		cfg.Port = DefaultPort
	}
	if cfg.WorkerWait == 0 {
		cfg.WorkerWait = 15 * time.Second
	}
	if cfg.ReadyTimeout == 0 {
		cfg.ReadyTimeout = 30 * time.Second
	}
	if cfg.MinBackoff == 0 {
		cfg.MinBackoff = time.Second
	}
	if cfg.MaxBackoff == 0 {
		cfg.MaxBackoff = time.Minute
	}
	if dir, err := filepath.Abs(cfg.Dir); err == nil {
		cfg.Dir = dir
	}
	return &Launcher{
		cfg:     cfg,
		http:    &http.Client{Timeout: 3 * time.Second},
		program: Program{Binary: cfg.Binary, Worker: cfg.HLSWorker, Version: cfg.Version, Override: cfg.Override},
		status:  LaunchStatus{State: Stopped},
	}
}

// Program returns the seedpipe and HLS worker the launcher runs.
func (l *Launcher) Program() Program {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.program
}

// Available reports whether there is a seedpipe to run.
func (l *Launcher) Available() bool { return l.Program().Binary != "" }

// Use makes p the seedpipe to run from the next Start on. It refuses while
// one runs: Switch replaces that.
func (l *Launcher) Use(p Program) error {
	l.op.Lock()
	defer l.op.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.run != nil {
		return errors.New("seedpipe is running")
	}
	l.program = p
	return nil
}

// Status returns a snapshot of seedpipe.
func (l *Launcher) Status() LaunchStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.status
}

// Endpoint returns seedpipe's address and token.
func (l *Launcher) Endpoint() (url, token string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return baseURL(l.status.Port), l.token
}

// startAttempts is how many times Start launches a seedpipe that exits while
// starting before it gives up.
const startAttempts = 3

var (
	errExited          = errors.New("seedpipe exited while starting")
	errStoppedStarting = errors.New("seedpipe was stopped while starting")
)

// Start launches seedpipe and returns once it answers. A crash after that is
// handled by restarting it until Stop.
func (l *Launcher) Start(ctx context.Context) error {
	l.op.Lock()
	defer l.op.Unlock()
	return l.start(ctx, "")
}

// start launches seedpipe. checked is the --web-hls flag of a worker whose
// check has just passed, or "" to check the worker now.
func (l *Launcher) start(ctx context.Context, checked string) error {
	l.mu.Lock()
	switch {
	case l.run != nil:
		l.mu.Unlock()
		return errors.New("seedpipe already started")
	case l.starting != nil:
		l.mu.Unlock()
		return errors.New("seedpipe is already starting")
	}
	job := &startJob{cancel: make(chan struct{}), done: make(chan struct{})}
	l.starting = job
	l.status = LaunchStatus{State: Starting}
	program := l.program
	l.mu.Unlock()
	defer close(job.done)
	defer func() {
		l.mu.Lock()
		if l.starting == job {
			l.starting = nil
		}
		l.mu.Unlock()
	}()

	fail := func(err error) error {
		l.mu.Lock()
		l.status.State, l.status.PID, l.status.LastError = Stopped, 0, err.Error()
		l.mu.Unlock()
		return err
	}
	if _, err := os.Stat(program.Binary); err != nil {
		return fail(fmt.Errorf("seedpipe program not found: %w", err))
	}
	if err := os.MkdirAll(l.cfg.Dir, 0o700); err != nil {
		return fail(fmt.Errorf("create the seedpipe directory: %w", err))
	}
	token, err := loadToken(l.cfg.Dir)
	if err != nil {
		return fail(err)
	}
	// seedpipe reads the user's own config.json unless told another: a
	// managed seedpipe has its own, empty one.
	if err := writeIfMissing(filepath.Join(l.cfg.Dir, "config.json"), "{}\n"); err != nil {
		return fail(err)
	}
	check := passedCheck(checked)
	if checked == "" {
		check = l.checkWorker(program.Worker)
	}
	started := false
	defer func() {
		if !started {
			check.end()
		}
	}()
	webHLS := ""
	wait := time.NewTimer(l.cfg.WorkerWait)
	defer wait.Stop()
	select {
	case webHLS = <-check.flag:
		check = nil
	case <-wait.C:
		slog.Info("seedpipe starts without HLS while its worker loads GStreamer")
	case <-ctx.Done():
		return fail(ctx.Err())
	case <-job.cancel:
		return fail(errStoppedStarting)
	}
	l.mu.Lock()
	l.token, l.webHLS = token, webHLS
	l.mu.Unlock()

	r, err := l.launch(ctx, job.cancel)
	for backoff, try := l.cfg.MinBackoff, 1; errors.Is(err, errExited) && try < startAttempts; backoff, try = min(backoff*2, l.cfg.MaxBackoff), try+1 {
		slog.Warn("seedpipe exited while starting; trying again", "in", backoff, "error", err)
		select {
		case <-ctx.Done():
			return fail(ctx.Err())
		case <-job.cancel:
			return fail(errStoppedStarting)
		case <-time.After(backoff):
		}
		r, err = l.launch(ctx, job.cancel)
	}
	if err != nil {
		return fail(err)
	}
	l.mu.Lock()
	select {
	case <-job.cancel: // Stop came as seedpipe answered
		l.mu.Unlock()
		l.terminate(r)
		return fail(errStoppedStarting)
	default:
	}
	r.check, started = check, true
	l.run = r
	l.mu.Unlock()
	go l.watch(r) // #nosec G118 -- the watcher outlives Start's context: seedpipe runs until Stop
	return nil
}

// Stop ends seedpipe, or a Start under way: SIGTERM (a shutdown request on
// Windows), then a kill after 10 seconds. A Switch under way ends too,
// starting nothing more, and Stop waits until it has.
func (l *Launcher) Stop() error {
	l.mu.Lock()
	l.stops++
	if job := l.starting; job != nil {
		l.starting = nil
		close(job.cancel)
	}
	if l.endSwitch != nil {
		l.endSwitch()
	}
	l.mu.Unlock()
	l.op.Lock()
	defer l.op.Unlock()
	return l.stop()
}

func (l *Launcher) stop() error {
	l.mu.Lock()
	r := l.run
	l.run = nil
	l.mu.Unlock()
	if r == nil {
		return nil
	}
	close(r.stop)
	<-r.done
	l.mu.Lock()
	l.status.State, l.status.PID = Stopped, 0
	l.mu.Unlock()
	return nil
}

// Restart stops seedpipe and starts it again.
func (l *Launcher) Restart(ctx context.Context) error {
	l.op.Lock()
	defer l.op.Unlock()
	if err := l.stop(); err != nil {
		return err
	}
	return l.start(ctx, "")
}

func (l *Launcher) launch(ctx context.Context, stop <-chan struct{}) (*run, error) {
	port, err := l.choosePort(ctx)
	if err != nil {
		return nil, err
	}
	out, err := os.OpenFile(filepath.Join(l.cfg.Dir, "seedpipe.out"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open seedpipe output: %w", err)
	}
	// Loopback only, with management for loopback clients only: Moviestracker
	// is its one client. The token goes in the environment, never argv.
	args := []string{
		"serve",
		"--listen", "127.0.0.1:" + strconv.Itoa(port),
		"--config", filepath.Join(l.cfg.Dir, "config.json"),
		"--state-dir", filepath.Join(l.cfg.Dir, "state"),
		"--log-file", filepath.Join(l.cfg.Dir, "seedpipe.log"),
		// Moviestracker looks for seedpipe's releases itself, unless an
		// administrator turned that off.
		"--no-update-check",
	}
	l.mu.Lock()
	if l.webHLS != "" {
		args = append(args, l.webHLS)
	}
	binary := l.program.Binary
	l.mu.Unlock()
	cmd := exec.Command(binary, args...) // #nosec G204 -- the configured seedpipe program; fixed flags
	cmd.Dir = l.cfg.Dir
	cmd.Env = append(l.env(), "SEEDPIPE_TOKEN="+l.token)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = childproc.SysProcAttr()
	if err := cmd.Start(); err != nil {
		_ = out.Close()
		return nil, fmt.Errorf("start seedpipe: %w", err)
	}
	childproc.Tie(cmd.Process)
	r := &run{cmd: cmd, port: port, exited: make(chan struct{}), stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		_ = out.Close()
		close(r.exited)
	}()
	version, err := l.waitReady(ctx, port, r.exited, stop)
	if err != nil {
		l.terminate(r)
		return nil, err
	}
	l.mu.Lock()
	l.status.State = Running
	l.status.Version, l.status.PID, l.status.Port = version, cmd.Process.Pid, port
	l.status.StartedAt = time.Now()
	token, trial := l.token, l.trial
	l.mu.Unlock()
	if l.cfg.OnReady != nil {
		l.cfg.OnReady(baseURL(port), token)
	}
	if l.cfg.OnSettled != nil && !trial {
		l.cfg.OnSettled(baseURL(port), token)
	}
	slog.Info("seedpipe running", "version", version, "port", port, "pid", cmd.Process.Pid)
	return r, nil
}

// env is the environment of seedpipe and its HLS worker, without the token.
func (l *Launcher) env() []string {
	env := append(withoutSeedpipeEnv(os.Environ()), l.cfg.Env...)
	if l.cfg.StartEnv != nil {
		env = append(env, l.cfg.StartEnv()...)
	}
	return env
}

// workerCheckTimeout bounds the HLS worker's check. GStreamer's first load
// after an install or an upgrade scans every plugin, and macOS checks each
// new library meanwhile; a scan that is killed saves nothing, so it must fit
// in one check.
const workerCheckTimeout = 3 * time.Minute

// workerCheck is a check of the HLS worker under way.
type workerCheck struct {
	// flag receives, once, the flag that gives seedpipe the worker, or ""
	// when there is none or it failed its check.
	flag   chan string
	cancel context.CancelFunc
}

// result is c's flag channel; a nil check never answers.
func (c *workerCheck) result() <-chan string {
	if c == nil {
		return nil
	}
	return c.flag
}

// passedCheck is a worker check that has passed with flag.
func passedCheck(flag string) *workerCheck {
	c := &workerCheck{flag: make(chan string, 1), cancel: func() {}}
	c.flag <- flag
	close(c.flag)
	return c
}

// end stops c and waits until its program is gone.
func (c *workerCheck) end() {
	if c != nil {
		c.cancel()
		<-c.flag
	}
}

// checkWorker starts the check of the HLS worker: seedpipe refuses to
// start with a worker that fails it.
func (l *Launcher) checkWorker(worker string) *workerCheck {
	ctx, cancel := context.WithTimeout(context.Background(), workerCheckTimeout)
	c := &workerCheck{flag: make(chan string, 1), cancel: cancel}
	go func() {
		defer close(c.flag)
		defer cancel()
		if worker == "" {
			return
		}
		if out, err := l.runWorkerCheck(ctx, worker); err != nil {
			if !errors.Is(ctx.Err(), context.Canceled) {
				slog.Info("seedpipe HLS is off: its worker check failed", "error", err, "output", out)
			}
			return
		}
		c.flag <- "--web-hls=" + worker
	}()
	return c
}

// HasWorker reports whether seedpipe has an HLS worker beside it.
func (l *Launcher) HasWorker() bool { return l.Program().Worker != "" }

// PrepareWorker runs the HLS worker's check once, waiting up to timeout. The
// first load of a GStreamer just downloaded is slow (macOS checks each new
// library, and GStreamer scans its plugins); afterwards the check at the
// next start passes at once, and seedpipe starts with the worker.
func (l *Launcher) PrepareWorker(ctx context.Context, timeout time.Duration) error {
	worker := l.Program().Worker
	if worker == "" {
		return errors.New("seedpipe has no HLS worker")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if out, err := l.runWorkerCheck(ctx, worker); err != nil {
		if out != "" {
			return fmt.Errorf("seedpipe's HLS worker cannot use GStreamer: %s", lastLine(out))
		}
		return fmt.Errorf("seedpipe's HLS worker cannot use GStreamer: %w", err)
	}
	return nil
}

// runWorkerCheck runs the --check of worker with seedpipe's environment and
// returns its output.
func (l *Launcher) runWorkerCheck(ctx context.Context, worker string) (string, error) {
	cmd := exec.CommandContext(ctx, worker, "--check") // #nosec G204 -- the configured worker program; a fixed flag
	cmd.Dir = l.cfg.Dir
	cmd.Env = l.env()
	cmd.SysProcAttr = childproc.SysProcAttr()
	// A child the check left holding its output must not hold Start.
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// lastLine is the last line of s.
func lastLine(s string) string {
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// withoutSeedpipeEnv drops the SEEDPIPE_* settings Moviestracker itself was
// started with (SEEDPIPE_URL and SEEDPIPE_TOKEN name an external seedpipe),
// so they cannot reconfigure the managed one.
func withoutSeedpipeEnv(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(strings.ToUpper(kv), "SEEDPIPE_") {
			out = append(out, kv)
		}
	}
	return out
}

func (l *Launcher) waitReady(ctx context.Context, port int, exited, stop <-chan struct{}) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, l.cfg.ReadyTimeout)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if version, err := l.version(ctx, port, l.token); err == nil {
			return version, nil
		}
		select {
		case <-exited:
			return "", fmt.Errorf("%w; see %s", errExited, filepath.Join(l.cfg.Dir, "seedpipe.out"))
		case <-stop:
			return "", errStoppedStarting
		case <-ctx.Done():
			return "", fmt.Errorf("seedpipe did not answer within %s", l.cfg.ReadyTimeout)
		case <-tick.C:
		}
	}
}

func (l *Launcher) watch(r *run) {
	defer close(r.done)
	// Deferred last, so it runs first: no check outlives its seedpipe.
	defer func() { r.check.end() }()
	backoff := l.cfg.MinBackoff
	stop := r.stop
	for {
		reason := ""
		select {
		case <-stop:
			l.terminate(r)
			return
		case flag := <-r.check.result():
			r.check = nil
			if flag == "" {
				continue
			}
			err := l.restartWithHLS(r, flag)
			if err == nil {
				continue
			}
			reason = "seedpipe did not start with its HLS worker: " + err.Error()
		case <-r.exited:
			reason = "seedpipe exited unexpectedly: " + exitReason(r.cmd)
		}
		l.mu.Lock()
		if time.Since(l.status.StartedAt) > time.Minute {
			backoff = l.cfg.MinBackoff
		}
		l.status.Restarts++
		l.status.State, l.status.PID = Restarting, 0
		l.status.LastError = reason
		l.mu.Unlock()
		slog.Warn("restarting seedpipe", "in", backoff, "reason", reason)
		for {
			select {
			case <-stop:
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, l.cfg.MaxBackoff)
			next, err := l.launch(context.Background(), stop)
			if err != nil && !errors.Is(err, errStoppedStarting) && l.dropHLS() {
				// Its GStreamer may have broken, gone away or been replaced
				// since the last check: seedpipe refuses such a worker, or
				// answers only once it has loaded every plugin, which a start
				// cut short begins anew. It runs without at once, and gets HLS
				// back above if the worker passes.
				slog.Warn("seedpipe did not start with its HLS worker; starting it without and checking the worker again", "error", err)
				r.check = l.checkWorker(l.Program().Worker)
				next, err = l.launch(context.Background(), stop)
			}
			if err == nil {
				r.cmd, r.port, r.exited = next.cmd, next.port, next.exited
				break
			}
			l.mu.Lock()
			l.status.LastError = err.Error()
			l.mu.Unlock()
		}
	}
}

// dropHLS makes the next launch one without the HLS worker, and reports
// whether the last one had it.
func (l *Launcher) dropHLS() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	had := l.webHLS != ""
	l.webHLS = ""
	return had
}

// restartWithHLS restarts the seedpipe of r with flag, now that its worker's
// check has passed. When that fails seedpipe is to be restarted without it,
// as after a crash.
func (l *Launcher) restartWithHLS(r *run, flag string) error {
	slog.Info("seedpipe's HLS worker is ready; restarting seedpipe with it")
	l.mu.Lock()
	l.webHLS = flag
	l.status.State, l.status.PID = Restarting, 0
	l.mu.Unlock()
	l.terminate(r)
	next, err := l.launch(context.Background(), r.stop)
	if err != nil {
		l.mu.Lock()
		l.webHLS = ""
		l.mu.Unlock()
		return err
	}
	r.cmd, r.port, r.exited = next.cmd, next.port, next.exited
	return nil
}

func (l *Launcher) terminate(r *run) {
	select {
	case <-r.exited:
		return
	default:
	}
	if runtime.GOOS == "windows" || r.cmd.Process.Signal(syscall.SIGTERM) != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		l.shutdown(ctx, r.port)
		cancel()
	}
	select {
	case <-r.exited:
	case <-time.After(10 * time.Second):
		_ = r.cmd.Process.Kill()
		<-r.exited
	}
}

func exitReason(cmd *exec.Cmd) string {
	if cmd.ProcessState == nil {
		return "unknown"
	}
	return cmd.ProcessState.String()
}

// choosePort returns the preferred port when it is free or held by a
// seedpipe of ours left by an earlier run (which is shut down), and a free
// port when something else holds it.
func (l *Launcher) choosePort(ctx context.Context) (int, error) {
	port := l.cfg.Port
	if childproc.PortFree(port) {
		return port, nil
	}
	if l.ownSeedpipeOn(ctx, port) {
		slog.Info("shutting down a seedpipe left by an earlier run", "port", port)
		l.shutdown(ctx, port)
		deadline := time.Now().Add(10 * time.Second)
		for !childproc.PortFree(port) {
			if time.Now().After(deadline) {
				return 0, fmt.Errorf("the seedpipe left on port %d did not stop", port)
			}
			time.Sleep(50 * time.Millisecond)
		}
		return port, nil
	}
	slog.Info("seedpipe port is taken by another program; using another", "taken", port)
	return childproc.AnyPort()
}

// ownSeedpipeOn reports whether port is held by a seedpipe that takes our
// token but refuses a wrong one: one started from this directory.
func (l *Launcher) ownSeedpipeOn(ctx context.Context, port int) bool {
	if _, err := l.version(ctx, port, l.token); err != nil {
		return false
	}
	_, err := l.version(ctx, port, l.token+"-wrong")
	return err != nil
}

func (l *Launcher) shutdown(ctx context.Context, port int) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL(port)+"/api/v1/shutdown", nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+l.token)
	if resp, err := l.http.Do(req); err == nil { // #nosec G704 -- our own loopback seedpipe
		_ = resp.Body.Close()
	}
}

// version reads seedpipe's status with token.
func (l *Launcher) version(ctx context.Context, port int, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL(port)+"/api/v1/status", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := l.http.Do(req) // #nosec G704 -- our own loopback seedpipe
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status returned %d", resp.StatusCode)
	}
	var st struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&st); err != nil {
		return "", err
	}
	return st.Version, nil
}

func baseURL(port int) string { return "http://127.0.0.1:" + strconv.Itoa(port) }

// loadToken returns the managed seedpipe's token from dir/token, creating
// it (owner-only) with a random token on first use.
func loadToken(dir string) (string, error) {
	path := filepath.Join(dir, "token")
	if raw, err := os.ReadFile(path); err == nil { // #nosec G304 -- seedpipe's own directory
		if t := strings.TrimSpace(string(raw)); len(t) >= 32 {
			return t, os.Chmod(path, 0o600)
		}
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate the seedpipe token: %w", err)
	}
	t := hex.EncodeToString(b)
	if err := os.WriteFile(path, []byte(t+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write the seedpipe token: %w", err)
	}
	return t, os.Chmod(path, 0o600)
}

func writeIfMissing(path, content string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	return nil
}

// FindBinary returns the seedpipe program to run: MT_SEEDPIPE_BIN when set
// (and "" if it does not exist, so a typo is not silently ignored), else
// "seedpipe" next to the Moviestracker executable, else
// <dataDir>/seedpipe/bin/seedpipe ("seedpipe.exe" on Windows). It returns ""
// when none exists.
func FindBinary(getenv func(string) string, executable, dataDir string) string {
	if custom := strings.TrimSpace(getenv("MT_SEEDPIPE_BIN")); custom != "" {
		if isProgram(custom) {
			return absolute(custom)
		}
		return ""
	}
	name := "seedpipe"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	for _, candidate := range []string{
		filepath.Join(filepath.Dir(executable), name),
		filepath.Join(dataDir, "seedpipe", "bin", name),
	} {
		if isProgram(candidate) {
			return absolute(candidate)
		}
	}
	return ""
}

// FindWorker returns the seedpipe-hls-worker beside the seedpipe program
// binary ("seedpipe-hls-worker.exe" on Windows), or "" when there is none.
func FindWorker(binary string) string {
	if binary == "" {
		return ""
	}
	name := "seedpipe-hls-worker"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if worker := filepath.Join(filepath.Dir(binary), name); isProgram(worker) {
		return absolute(worker)
	}
	return ""
}

// windowsGStreamer is the file that tells a Windows GStreamer's bin folder.
const windowsGStreamer = "gstreamer-1.0-0.dll"

// GStreamerEnv is the environment that lets the HLS worker load the
// GStreamer Moviestracker downloaded into dir: its libraries, plugins and
// plugin scanner. It is nil for "" or a folder without GStreamer.
func GStreamerEnv(dir string, getenv func(string) string) []string {
	if dir == "" {
		return nil
	}
	if bin := filepath.Join(dir, "bin"); exists(filepath.Join(bin, windowsGStreamer)) {
		return []string{
			firstOnPath(bin, getenv),
			"GST_PLUGIN_SYSTEM_PATH_1_0=" + filepath.Join(dir, "lib", "gstreamer-1.0"),
			"GST_PLUGIN_SCANNER_1_0=" + filepath.Join(dir, "libexec", "gstreamer-1.0", "gst-plugin-scanner.exe"),
			// Nothing of another GStreamer on the computer: not its
			// plugins, nor the list of them it keeps for the user.
			"GST_PLUGIN_PATH_1_0=", "GST_PLUGIN_PATH=",
			"GST_REGISTRY_1_0=" + filepath.Join(dir, "registry.bin"),
		}
	}
	lib := filepath.Join(dir, "lib")
	if _, err := os.Stat(filepath.Join(lib, "libgstreamer-1.0.0.dylib")); err != nil {
		return nil
	}
	env := []string{
		"DYLD_FALLBACK_LIBRARY_PATH=" + lib,
		"GST_PLUGIN_SYSTEM_PATH_1_0=" + filepath.Join(lib, "gstreamer-1.0"),
	}
	if scanner := filepath.Join(dir, "libexec", "gstreamer-1.0", "gst-plugin-scanner"); exists(scanner) {
		env = append(env, "GST_PLUGIN_SCANNER_1_0="+scanner)
	}
	return env
}

// SystemGStreamerEnv is the environment that lets the HLS worker load the
// official GStreamer MSVC runtime installed on Windows: its bin folder,
// named by the installer's GSTREAMER_1_0_ROOT_MSVC_<CPU>, first on PATH.
// It is nil when no such GStreamer is installed.
func SystemGStreamerEnv(getenv func(string) string) []string {
	for _, name := range []string{"GSTREAMER_1_0_ROOT_MSVC_X86_64", "GSTREAMER_1_0_ROOT_MSVC_ARM64"} {
		root := strings.TrimSpace(getenv(name))
		if root == "" {
			continue
		}
		// The installer names the runtime's folder; some guides name its bin.
		bin := filepath.Join(root, "bin")
		if !exists(filepath.Join(bin, windowsGStreamer)) {
			bin = filepath.Clean(root)
			if !exists(filepath.Join(bin, windowsGStreamer)) {
				continue
			}
		}
		return []string{firstOnPath(bin, getenv)}
	}
	return nil
}

// firstOnPath is PATH with bin before the rest: Windows looks for the
// libraries of a program there.
func firstOnPath(bin string, getenv func(string) string) string {
	if old := getenv("PATH"); old != "" {
		bin += string(filepath.ListSeparator) + old
	}
	return "PATH=" + bin
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isProgram(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Ext(path), ".exe")
	}
	return info.Mode().Perm()&0o111 != 0
}

func absolute(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}
