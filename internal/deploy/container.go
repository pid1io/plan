package deploy

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"time"
)

// releaseTag names one build: the UTC time it was made.
func releaseTag() string { return time.Now().UTC().Format("20060102-150405") }

// writeContext writes the project as a tar build context, leaving out what
// is never uploaded (.git, .env files, dependency folders): see addTree.
func writeContext(w io.Writer, dir string) error {
	tw := tar.NewWriter(w)
	if err := addTree(tw, dir); err != nil {
		return err
	}
	return tw.Close()
}

// contextTarGz writes the build context to a temporary .tar.gz file.
func contextTarGz(dir string) (path string, cleanup func(), err error) {
	f, err := os.CreateTemp("", "deployablerepo-context-*.tar.gz")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { os.Remove(f.Name()) }
	zw := gzip.NewWriter(f)
	err = writeContext(zw, dir)
	if err == nil {
		err = zw.Close()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		cleanup()
		return "", nil, err
	}
	return f.Name(), cleanup, nil
}
