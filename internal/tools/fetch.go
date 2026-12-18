package tools

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var client = &http.Client{Timeout: 30 * time.Minute}

// download fetches url into dir, verifying its SHA-256, and returns the file path.
func download(url, wantSHA, dir string) (string, error) {
	name := url[strings.LastIndex(url, "/")+1:]
	if i := strings.IndexAny(name, "?#"); i >= 0 {
		name = name[:i]
	}
	dst := filepath.Join(dir, name)
	resp, err := client.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", url, resp.Status)
	}
	f, err := os.Create(dst)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	p := &progress{name: name, total: resp.ContentLength, start: time.Now()}
	_, err = io.Copy(io.MultiWriter(f, h, p), resp.Body)
	p.done()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dst)
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, wantSHA) {
		os.Remove(dst)
		return "", fmt.Errorf("checksum mismatch for %s: got %s, want %s (download corrupted or tampered with)", name, got, wantSHA)
	}
	return dst, nil
}

type progress struct {
	name        string
	total, n    int64
	start, last time.Time
}

func (p *progress) Write(b []byte) (int, error) {
	p.n += int64(len(b))
	if time.Since(p.last) > 300*time.Millisecond {
		p.last = time.Now()
		p.print()
	}
	return len(b), nil
}

func (p *progress) print() {
	mb := float64(p.n) / (1 << 20)
	if p.total > 0 {
		fmt.Printf("\r   downloading %s  %5.1f / %.1f MB (%3.0f%%)", p.name, mb, float64(p.total)/(1<<20), 100*float64(p.n)/float64(p.total))
	} else {
		fmt.Printf("\r   downloading %s  %5.1f MB", p.name, mb)
	}
}

func (p *progress) done() {
	p.print()
	fmt.Printf("  %s\n", time.Since(p.start).Round(time.Second))
}

// safeJoin refuses archive entries that would escape dst ("zip slip").
func safeJoin(dst, name string) (string, error) {
	p := filepath.Join(dst, filepath.FromSlash(name))
	if p != dst && !strings.HasPrefix(p, dst+string(filepath.Separator)) {
		return "", fmt.Errorf("archive entry %q escapes the target folder", name)
	}
	return p, nil
}

func extract(archive, dst string) error {
	switch {
	case strings.HasSuffix(archive, ".zip"):
		return unzip(archive, dst)
	case strings.HasSuffix(archive, ".tar.gz"), strings.HasSuffix(archive, ".tgz"):
		return untgz(archive, dst)
	}
	return fmt.Errorf("don't know how to unpack %s", archive)
}

func unzip(archive, dst string) error {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		p, err := safeJoin(dst, f.Name)
		if err != nil {
			return err
		}
		mode := f.Mode()
		switch {
		case f.FileInfo().IsDir():
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
			continue
		case mode&fs.ModeSymlink != 0:
			rc, err := f.Open()
			if err != nil {
				return err
			}
			target, _ := io.ReadAll(rc)
			rc.Close()
			if err := symlink(string(target), p, dst); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		err = writeFile(p, rc, fileMode(mode))
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func untgz(archive, dst string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		p, err := safeJoin(dst, h.Name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := symlink(h.Linkname, p, dst); err != nil {
				return err
			}
		case tar.TypeLink:
			src, err := safeJoin(dst, h.Linkname)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.Link(src, p); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := writeFile(p, tr, fileMode(fs.FileMode(h.Mode))); err != nil {
				return err
			}
		}
	}
}

func fileMode(m fs.FileMode) fs.FileMode {
	if m.Perm()&0o111 != 0 {
		return 0o755
	}
	return 0o644
}

func writeFile(p string, r io.Reader, mode fs.FileMode) error {
	out, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// symlink creates a link, refusing targets outside root.
func symlink(target, p, root string) error {
	resolved := target
	if !filepath.IsAbs(target) {
		resolved = filepath.Join(filepath.Dir(p), target)
	}
	if !strings.HasPrefix(filepath.Clean(resolved), root) {
		return fmt.Errorf("archive symlink %s -> %s escapes the target folder", p, target)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	_ = os.Remove(p)
	return os.Symlink(target, p)
}

// findFile looks for a file by name under root (installers whose exact
// layout varies between versions).
func findFile(root, name string) (string, error) {
	var found string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == name && found == "" {
			found = p
			return fs.SkipAll
		}
		return nil
	})
	if found == "" {
		return "", fmt.Errorf("%s not found after unpacking", name)
	}
	return found, nil
}
