package spupdate

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

const (
	sumsFile      = "SHA256SUMS"
	downloadTries = 3
	maxArchive    = 512 << 20
	maxFile       = 1 << 30 // of an unpacked file
)

// newClient is a client that never leaves HTTPS once on it.
func newClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
			return errors.New("refused a redirect to an insecure address")
		}
		return nil
	}}
}

// fetch downloads rel, checks it and unpacks it; it returns the folder with
// the files.
func (u *Updater) fetch(ctx context.Context, rel *release) (string, error) {
	u.mu.Lock()
	u.total = rel.size
	u.mu.Unlock()
	if err := os.RemoveAll(u.scratch()); err != nil {
		return "", failure{ErrTextArchive, err}
	}
	if err := os.MkdirAll(u.scratch(), 0o700); err != nil {
		return "", failure{ErrTextArchive, err}
	}
	base := u.site + "/" + Repo + "/releases/download/v" + rel.version.String() + "/"
	var sums strings.Builder
	if _, err := u.get(ctx, base+sumsFile, 1<<20, func() (io.Writer, error) { sums.Reset(); return &sums, nil }); err != nil {
		return "", failure{ErrTextDownload, err}
	}
	want, ok := sumOf(sums.String(), rel.asset)
	if !ok {
		return "", failure{ErrTextChecksum, fmt.Errorf("%s does not list %s", sumsFile, rel.asset)}
	}
	// The release Moviestracker is tested with has its checksums built in.
	if lock := seedpipe.Bundled(); lock.Version == rel.version.String() && lock.Archives[rel.asset] != want {
		return "", failure{ErrTextChecksum, fmt.Errorf("%s of %s is not the one Moviestracker knows", sumsFile, rel.asset)}
	}
	archive := filepath.Join(u.scratch(), rel.asset)
	f, err := os.OpenFile(archive, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600) // #nosec G304 -- the updater's own folder
	if err != nil {
		return "", failure{ErrTextArchive, err}
	}
	defer func() { _ = f.Close() }()
	sum, err := u.get(ctx, base+rel.asset, maxArchive, func() (io.Writer, error) {
		u.downloaded.Store(0)
		if err := f.Truncate(0); err != nil {
			return nil, err
		}
		_, err := f.Seek(0, io.SeekStart)
		return io.MultiWriter(f, counter{u}), err
	})
	if err != nil {
		return "", failure{ErrTextDownload, err}
	}
	if sum != want {
		return "", failure{ErrTextChecksum, fmt.Errorf("the checksum of %s is %s, not %s", rel.asset, sum, want)}
	}
	if err := f.Close(); err != nil {
		return "", failure{ErrTextArchive, err}
	}
	files := filepath.Join(u.scratch(), "files")
	if err := os.Mkdir(files, 0o700); err != nil {
		return "", failure{ErrTextArchive, err}
	}
	if err := unpack(ctx, archive, files); err != nil {
		return "", failure{ErrTextArchive, err}
	}
	return files, nil
}

// counter adds what is written to the bytes downloaded.
type counter struct{ u *Updater }

func (c counter) Write(b []byte) (int, error) {
	c.u.downloaded.Add(int64(len(b)))
	return len(b), nil
}

// errForGood is a download failure that trying again does not mend.
type errForGood struct{ error }

// get downloads url, of at most limit bytes, into the writer open returns
// anew for each attempt, and returns its SHA-256.
func (u *Updater) get(ctx context.Context, url string, limit int64, open func() (io.Writer, error)) (string, error) {
	var err error
	for try := range downloadTries {
		if try > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(u.retryEvery):
			}
		}
		var sum string
		if sum, err = u.getOnce(ctx, url, limit, open); err == nil {
			return sum, nil
		}
		if _, final := errors.AsType[errForGood](err); final || ctx.Err() != nil {
			break
		}
	}
	return "", err
}

func (u *Updater) getOnce(ctx context.Context, url string, limit int64, open func() (io.Writer, error)) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	silent := time.AfterFunc(u.stall, cancel)
	defer silent.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", errForGood{err}
	}
	resp, err := u.client.Do(req) // #nosec G704 -- an address built from seedpipe's repository and a parsed version
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("%s answered %s", url, resp.Status)
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			return "", err
		}
		return "", errForGood{err}
	}
	w, err := open()
	if err != nil {
		return "", errForGood{err}
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(alive{resp.Body, silent, u.stall}, limit+1))
	if err != nil {
		return "", err
	}
	if n > limit {
		return "", errForGood{fmt.Errorf("%s is larger than it should be", url)}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// alive reads r, putting off silent while bytes arrive.
type alive struct {
	r      io.Reader
	silent *time.Timer
	stall  time.Duration
}

func (a alive) Read(b []byte) (int, error) {
	n, err := a.r.Read(b)
	if n > 0 {
		a.silent.Reset(a.stall)
	}
	return n, err
}

// sumOf is the SHA-256 that a SHA256SUMS file lists for name.
func sumOf(sums, name string) (string, bool) {
	for line := range strings.Lines(sums) {
		f := strings.Fields(line)
		if len(f) != 2 || strings.TrimPrefix(f[1], "*") != name {
			continue
		}
		if raw, err := hex.DecodeString(f[0]); err != nil || len(raw) != sha256.Size {
			return "", false
		}
		return strings.ToLower(f[0]), true
	}
	return "", false
}

func programName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// wanted is the file name an archive entry installs as: seedpipe, its HLS
// worker and the licenses, from the archive's one top folder. Everything
// else is left out. The name is this list's, never the archive's, so nothing
// lands outside the install.
func wanted(entry string) (string, bool) {
	dir, base := path.Split(entry)
	if dir = strings.TrimSuffix(dir, "/"); dir == "" || dir == ".." || dir == "." || strings.ContainsAny(dir, `/\`) {
		return "", false
	}
	for _, name := range []string{programName("seedpipe"), programName("seedpipe-hls-worker"), "LICENSE", "NOTICE", "THIRD-PARTY-LICENSES.txt"} {
		if base == name {
			return name, true
		}
	}
	return "", false
}

// unpack writes the wanted files of archive into out.
func unpack(ctx context.Context, archive, out string) error {
	if strings.HasSuffix(archive, ".zip") {
		z, err := zip.OpenReader(archive)
		if err != nil {
			return err
		}
		defer func() { _ = z.Close() }()
		for _, f := range z.File {
			name, ok := wanted(f.Name)
			if !ok || !f.Mode().IsRegular() {
				continue
			}
			r, err := f.Open()
			if err != nil {
				return err
			}
			err = writeFile(ctx, r, filepath.Join(out, name))
			_ = r.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}
	f, err := os.Open(archive) // #nosec G304 -- the updater's own folder
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	for t := tar.NewReader(gz); ; {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name, ok := wanted(h.Name)
		if !ok || h.Typeflag != tar.TypeReg {
			continue
		}
		if err := writeFile(ctx, t, filepath.Join(out, name)); err != nil {
			return err
		}
	}
}

// writeFile writes r to the new file at to, on disk before it returns.
// Programs can be run by the user only.
func writeFile(ctx context.Context, r io.Reader, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if strings.HasPrefix(filepath.Base(to), "seedpipe") {
		mode = 0o700
	}
	f, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode) // #nosec G304 -- a fixed name in the updater's own folder
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, maxFile+1))
	if err == nil && n > maxFile {
		err = fmt.Errorf("%s is larger than it should be", filepath.Base(to))
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// place moves the unpacked files to dir and marks them complete, last.
func place(ctx context.Context, files, dir, version string) (seedpipe.Program, error) {
	p := seedpipe.Program{
		Binary:  filepath.Join(dir, programName("seedpipe")),
		Worker:  filepath.Join(dir, programName("seedpipe-hls-worker")),
		Version: version,
	}
	for _, name := range []string{filepath.Base(p.Binary), filepath.Base(p.Worker)} {
		if _, err := os.Stat(filepath.Join(files, name)); err != nil {
			return p, fmt.Errorf("the release lacks %s: %w", name, err)
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return p, err
	}
	if err := rename(ctx, files, dir); err != nil {
		return p, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return p, err
	}
	p.Binary, p.Worker = filepath.Join(abs, filepath.Base(p.Binary)), filepath.Join(abs, filepath.Base(p.Worker))
	return p, os.WriteFile(filepath.Join(dir, seedpipe.OKFile), nil, 0o600)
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
