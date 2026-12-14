package gstinstall

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Package is one of GStreamer's Windows packages: a Python wheel, which is a
// zip file. Nothing in it is run to install it.
type Package struct {
	Name, URL, SHA256 string
	Size              int64
}

// Release is a GStreamer version with the packages that hold it.
type Release struct {
	Version  string
	Packages []Package
}

//go:embed windows.lock
var windowsLock string

// WindowsRelease is the GStreamer for Windows this Moviestracker installs,
// as windows.lock pins it.
func WindowsRelease() Release {
	var rel Release
	for line := range strings.Lines(windowsLock) {
		f := strings.Fields(line)
		switch {
		case len(f) == 2 && f[0] == "version":
			rel.Version = f[1]
		case len(f) == 4 && f[0] != "#":
			size, _ := strconv.ParseInt(f[1], 10, 64)
			rel.Packages = append(rel.Packages, Package{Name: f[0], Size: size, SHA256: f[2], URL: f[3]})
		}
	}
	return rel
}

// workerPlugins are the plugins seedpipe's HLS worker uses: those its check
// asks for, dcaparse and avdec_dca for DTS (audioparsers, libav), and gio,
// which hlssink2 writes segments through. The check does not mention gio;
// without it the worker passes, plays, and fails many seeks.
// The other 240 or so would only slow down GStreamer's first scan.
var workerPlugins = []string{
	"audioconvert", "audioparsers", "audioresample", "codectimestamper", "coreelements", "gio", "hls", "libav",
	"matroska", "mpegtsmux", "multifile", "soup", "subenc", "subparse", "videoparsersbad",
}

// windowsLibrary is the file that tells a Windows GStreamer is there.
var windowsLibrary = filepath.Join("bin", "gstreamer-1.0-0.dll")

// maxFile bounds one unpacked file; the largest is 27 MB.
const maxFile = 256 << 20

// packages installs a Release by unpacking what seedpipe's HLS worker uses
// of it into root/<version>: no setup program, no administrator, nothing
// outside root.
type packages struct {
	rel  Release
	root string

	client     *http.Client
	retryEvery time.Duration // between attempts
	stall      time.Duration // a download silent for so long is tried again

	downloaded atomic.Int64
	unpacking  atomic.Bool
}

// downloadTries is how many times in a row a download may bring nothing new.
const downloadTries = 10

func newPackages(rel Release, root string) *packages {
	recoverInstall(root)
	return &packages{rel: rel, root: root, client: &http.Client{}, retryEvery: 3 * time.Second, stall: time.Minute}
}

func (p *packages) pinned() (string, int64) {
	var size int64
	for _, pkg := range p.rel.Packages {
		size += pkg.Size
	}
	return p.rel.Version, size
}

func (p *packages) from() (string, int64) { return "pypi.org", 150 << 20 }

func (p *packages) begin() {
	p.downloaded.Store(0)
	p.unpacking.Store(false)
}

func (p *packages) progress(int64) (Phase, int64) {
	if p.unpacking.Load() {
		return Installing, 0
	}
	return Downloading, p.downloaded.Load()
}

func (p *packages) install(ctx context.Context) error {
	work := filepath.Join(p.root, ".download")
	if err := os.RemoveAll(work); err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	if err := os.MkdirAll(work, 0o750); err != nil {
		return err
	}
	var files []string
	for _, pkg := range p.rel.Packages {
		file := filepath.Join(work, pkg.Name+".zip")
		if err := p.download(ctx, pkg, file); err != nil {
			return err
		}
		files = append(files, file)
	}
	p.unpacking.Store(true)
	out := filepath.Join(work, "x")
	for i, pkg := range p.rel.Packages {
		if err := unpack(ctx, files[i], pkg.Name, out); err != nil {
			return fmt.Errorf("cannot unpack %s: %w", pkg.Name, err)
		}
		_ = os.Remove(files[i]) // its space is better used by the next one
	}
	needed := []string{windowsLibrary}
	for _, plugin := range workerPlugins {
		needed = append(needed, filepath.Join("lib", "gstreamer-1.0", "gst"+plugin+".dll"))
	}
	for _, f := range needed {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			return fmt.Errorf("the download has no %s", filepath.Base(f))
		}
	}
	return p.swapIn(ctx, out)
}

// swapIn makes out root/<version>. An older version stays for now: a running
// torrent server still uses it (see tidy). The same version makes room, and
// so does a newer one, which the torrent server would prefer (InstalledIn).
func (p *packages) swapIn(ctx context.Context, out string) (err error) {
	aside := filepath.Join(p.root, ".download", "old")
	if err := os.MkdirAll(aside, 0o750); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			restore(p.root)
		}
	}()
	for _, version := range versionsIn(p.root) {
		if slices.Compare(versionOf(version), versionOf(p.rel.Version)) < 0 {
			continue
		}
		// Windows does not move files a program has loaded.
		if rename(ctx, filepath.Join(p.root, version), filepath.Join(aside, version)) != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("GStreamer is in use: stop what is playing and try again")
		}
	}
	return rename(ctx, out, filepath.Join(p.root, p.rel.Version))
}

// restore puts back the versions swapIn moved aside.
func restore(root string) {
	aside := filepath.Join(root, ".download", "old")
	for _, version := range versionsIn(aside) {
		if _, err := os.Stat(filepath.Join(root, version)); err != nil {
			_ = os.Rename(filepath.Join(aside, version), filepath.Join(root, version))
		}
	}
}

// recoverInstall tidies an install that ended with Moviestracker: a
// GStreamer it had moved aside comes back unless another is there.
func recoverInstall(root string) {
	if _, installed := InstalledIn(root); !installed {
		restore(root)
	}
	_ = os.RemoveAll(filepath.Join(root, ".download"))
}

// tidy removes versions other than the installed one. What a program still
// holds open stays until the next install.
func (p *packages) tidy() {
	entries, _ := os.ReadDir(p.root)
	for _, e := range entries {
		if e.Name() != p.rel.Version {
			_ = os.RemoveAll(filepath.Join(p.root, e.Name()))
		}
	}
}

// rename moves from to to, trying for a few seconds: on Windows a virus
// scanner holds files just written for a moment.
func rename(ctx context.Context, from, to string) error {
	var err error
	for range 20 {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return err
}

// errForGood is a download failure that trying again does not mend.
type errForGood struct{ error }

// download fetches pkg into file and checks it, going on where a dropped or
// silent connection stopped.
func (p *packages) download(ctx context.Context, pkg Package, file string) error {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600) // #nosec G304 -- in the installer's own folder
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var have int64
	for tries := 0; have < pkg.Size; {
		n, err := p.fetch(ctx, pkg, f, have)
		have += n
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if have >= pkg.Size {
			break
		}
		var final errForGood
		if errors.As(err, &final) {
			return final.error
		}
		if tries++; n > 0 {
			tries = 0
		}
		if tries >= downloadTries {
			return fmt.Errorf("could not download %s: %w", pkg.Name, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(p.retryEvery):
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if sum := hex.EncodeToString(h.Sum(nil)); sum != pkg.SHA256 {
		return fmt.Errorf("the checksum of %s is %s, not %s", pkg.Name, sum, pkg.SHA256)
	}
	return f.Close()
}

// fetch appends to f, which holds the first have bytes of pkg, what one
// request brings of the rest, and returns how much that was.
func (p *packages) fetch(ctx context.Context, pkg Package, f *os.File, have int64) (int64, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	silent := time.AfterFunc(p.stall, cancel)
	defer silent.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pkg.URL, nil)
	if err != nil {
		return 0, errForGood{err}
	}
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := p.client.Do(req) // #nosec G704 -- a pinned address
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	skip := int64(0)
	switch {
	case resp.StatusCode == http.StatusPartialContent && strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", have)):
	case resp.StatusCode == http.StatusOK:
		skip = have // the server starts over
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout:
		return 0, fmt.Errorf("the server answered %s", resp.Status)
	default:
		return 0, errForGood{fmt.Errorf("could not download %s: the server answered %s", pkg.Name, resp.Status)}
	}
	if resp.ContentLength > pkg.Size-have+skip {
		return 0, errForGood{fmt.Errorf("%s is larger than it should be", pkg.Name)}
	}
	if _, err := io.CopyN(io.Discard, &watched{resp.Body, silent, p.stall, nil}, skip); err != nil {
		return 0, err
	}
	body := &watched{resp.Body, silent, p.stall, &p.downloaded}
	n, err := io.Copy(io.NewOffsetWriter(f, have), io.LimitReader(body, pkg.Size-have))
	if err == nil && have+n < pkg.Size {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// watched reads r, putting off silent while bytes arrive and adding them to
// count.
type watched struct {
	r      io.Reader
	silent *time.Timer
	stall  time.Duration
	count  *atomic.Int64
}

func (w *watched) Read(b []byte) (int, error) {
	n, err := w.r.Read(b)
	if n > 0 {
		w.silent.Reset(w.stall)
		if w.count != nil {
			w.count.Add(int64(n))
		}
	}
	return n, err
}

// unpack writes into out the files of package name in the zip file that
// seedpipe's HLS worker uses.
func unpack(ctx context.Context, file, name, out string) error {
	z, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer func() { _ = z.Close() }()
	for _, f := range z.File {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		entry := f.Name
		if strings.Contains(entry, "..") { // wanted refuses these too; nothing may leave out
			continue
		}
		dir, base, ok := wanted(entry, name)
		if !ok {
			continue
		}
		dir = filepath.Join(out, filepath.FromSlash(dir))
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
		if err := writeFile(f, filepath.Join(dir, base)); err != nil {
			return err
		}
	}
	return nil
}

// wanted reports whether seedpipe's HLS worker uses the file entry of the
// package name, and the folder and file name it installs as. It takes all
// shared libraries, since some are loaded by name while it runs, but only
// the plugins it uses. Only known folders and plain file names pass, so
// nothing lands outside the install.
func wanted(entry, name string) (dir, base string, ok bool) {
	_, rel, found := strings.Cut(entry, ".data/purelib/"+name+"/")
	if !found {
		return "", "", false
	}
	dir, base = path.Split(rel)
	dir = strings.TrimSuffix(dir, "/")
	if strings.ContainsAny(base, `\:`) {
		return "", "", false
	}
	switch dir {
	case "bin":
		ok = strings.HasSuffix(base, ".dll")
	case "libexec/gstreamer-1.0":
		ok = base == "gst-plugin-scanner.exe"
	case "lib/gstreamer-1.0":
		for _, plugin := range workerPlugins {
			ok = ok || base == "gst"+plugin+".dll"
		}
	}
	return dir, base, ok
}

func writeFile(f *zip.File, to string) error {
	if f.UncompressedSize64 > maxFile {
		return fmt.Errorf("%s is too large", path.Base(f.Name))
	}
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	w, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700) // #nosec G302 G304 -- a program or library; wanted chose its name
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, io.LimitReader(r, maxFile)); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}
