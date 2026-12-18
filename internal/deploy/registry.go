package deploy

// Pushing an image to a container registry over its HTTP API (the OCI
// distribution protocol), from a `docker save` archive. This replaces
// `docker login` + `docker push`, which would store the registry password
// (here the provider's API token) in ~/.docker/config.json: the token is
// only ever held in memory.

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	mediaManifest = "application/vnd.docker.distribution.manifest.v2+json"
	mediaConfig   = "application/vnd.docker.container.image.v1+json"
	mediaLayer    = "application/vnd.docker.image.rootfs.diff.tar.gzip"
)

// blob is a file to upload, with its digest and size.
type blob struct {
	path   string
	digest string
	size   int64
}

// savedImage is an image unpacked from `docker save`, ready to push: the
// config and each layer gzipped.
type savedImage struct {
	dir    string
	config blob
	layers []blob
}

func (s *savedImage) Close() { os.RemoveAll(s.dir) }

// loadSaved unpacks a `docker save` archive (both the classic layout and
// the OCI layout newer Docker writes have manifest.json).
func loadSaved(archive string) (*savedImage, error) {
	dir, err := os.MkdirTemp("", "deployablerepo-image-")
	if err != nil {
		return nil, err
	}
	img := &savedImage{dir: dir}
	fail := func(err error) (*savedImage, error) { img.Close(); return nil, err }
	f, err := os.Open(archive)
	if err != nil {
		return fail(err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fail(fmt.Errorf("reading the saved image: %w", err))
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := path.Clean("/" + h.Name)[1:] // never outside dir
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return fail(err)
		}
		out, err := os.Create(p)
		if err != nil {
			return fail(err)
		}
		_, err = io.Copy(out, tr)
		out.Close()
		if err != nil {
			return fail(err)
		}
	}
	var manifest []struct {
		Config string
		Layers []string
	}
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return fail(fmt.Errorf("the saved image has no manifest.json: %w", err))
	}
	if err := json.Unmarshal(b, &manifest); err != nil || len(manifest) != 1 {
		return fail(fmt.Errorf("the saved image's manifest.json isn't one image"))
	}
	in := func(n string) string { return filepath.Join(dir, filepath.FromSlash(path.Clean("/" + n)[1:])) }
	if img.config, err = fileBlob(in(manifest[0].Config)); err != nil {
		return fail(err)
	}
	for _, l := range manifest[0].Layers {
		lb, err := gzipLayer(in(l))
		if err != nil {
			return fail(err)
		}
		img.layers = append(img.layers, lb)
	}
	return img, nil
}

func fileBlob(p string) (blob, error) {
	f, err := os.Open(p)
	if err != nil {
		return blob{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return blob{}, err
	}
	return blob{path: p, digest: "sha256:" + hex.EncodeToString(h.Sum(nil)), size: n}, nil
}

// gzipLayer returns the layer gzipped: as it is if it already is, or
// compressed into a new file. The image config's diff_ids name the
// uncompressed layers, so they stay valid either way.
func gzipLayer(p string) (blob, error) {
	f, err := os.Open(p)
	if err != nil {
		return blob{}, err
	}
	magic := make([]byte, 4)
	n, _ := io.ReadFull(f, magic)
	magic = magic[:n]
	switch {
	case len(magic) >= 2 && magic[0] == 0x1f && magic[1] == 0x8b:
		f.Close()
		return fileBlob(p)
	case len(magic) == 4 && string(magic) == "\x28\xb5\x2f\xfd":
		f.Close()
		return blob{}, fmt.Errorf("the image has zstd-compressed layers, which can't be pushed this way; build it with gzip or uncompressed layers")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return blob{}, err
	}
	defer f.Close()
	out, err := os.Create(p + ".gz")
	if err != nil {
		return blob{}, err
	}
	zw, _ := gzip.NewWriterLevel(out, gzip.BestSpeed)
	_, err = io.Copy(zw, bufio.NewReader(f))
	if err == nil {
		err = zw.Close()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return blob{}, err
	}
	os.Remove(p)
	return fileBlob(p + ".gz")
}

// registryClient pushes to one registry with a username and password,
// exchanged for a bearer token when the registry asks for one.
type registryClient struct {
	base       string // https://registry.digitalocean.com
	user, pass string
	http       *http.Client
	bearer     string
	basic      bool
}

func (r *registryClient) client() *http.Client {
	if r.http != nil {
		return r.http
	}
	return &http.Client{Timeout: 30 * time.Minute}
}

// login answers the registry's challenge for a push to repo.
func (r *registryClient) login(repo string) error {
	resp, err := r.client().Get(r.base + "/v2/")
	if err != nil {
		return fmt.Errorf("container registry: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	ch := resp.Header.Get("WWW-Authenticate")
	if strings.HasPrefix(strings.ToLower(ch), "basic") {
		r.basic = true
		return nil
	}
	params := challengeParams(ch)
	if params["realm"] == "" {
		return fmt.Errorf("container registry: unexpected answer %s with no sign-in instructions", resp.Status)
	}
	q := url.Values{"scope": {"repository:" + repo + ":pull,push"}}
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	req, _ := http.NewRequest("GET", params["realm"]+"?"+q.Encode(), nil)
	req.SetBasicAuth(r.user, r.pass)
	resp, err = r.client().Do(req)
	if err != nil {
		return fmt.Errorf("container registry sign-in: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("container registry sign-in: %s", resp.Status)
	}
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		return fmt.Errorf("container registry sign-in: %w", err)
	}
	r.bearer = tok.Token
	if r.bearer == "" {
		r.bearer = tok.AccessToken
	}
	return nil
}

// challengeParams reads Bearer realm="...",service="...",scope="...".
func challengeParams(h string) map[string]string {
	out := map[string]string{}
	if i := strings.IndexByte(h, ' '); i >= 0 {
		h = h[i+1:]
	}
	for len(h) > 0 {
		eq := strings.IndexByte(h, '=')
		if eq < 0 {
			break
		}
		k := strings.ToLower(strings.TrimSpace(strings.TrimLeft(h[:eq], ", ")))
		h = h[eq+1:]
		var v string
		if strings.HasPrefix(h, `"`) {
			end := strings.IndexByte(h[1:], '"')
			if end < 0 {
				break
			}
			v, h = h[1:end+1], h[end+2:]
		} else {
			end := strings.IndexByte(h, ',')
			if end < 0 {
				end = len(h)
			}
			v, h = h[:end], h[end:]
		}
		out[k] = v
	}
	return out
}

func (r *registryClient) do(req *http.Request) (*http.Response, error) {
	switch {
	case r.bearer != "":
		req.Header.Set("Authorization", "Bearer "+r.bearer)
	case r.basic:
		req.SetBasicAuth(r.user, r.pass)
	}
	return r.client().Do(req)
}

func registryErr(what string, resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var e struct {
		Errors []struct{ Code, Message string }
	}
	msg := resp.Status
	if json.Unmarshal(b, &e) == nil && len(e.Errors) > 0 {
		msg = e.Errors[0].Message + " (" + e.Errors[0].Code + ")"
	}
	return fmt.Errorf("container registry: %s: %s", what, msg)
}

// pushBlob uploads b unless the registry already has it.
func (r *registryClient) pushBlob(repo string, b blob) error {
	req, _ := http.NewRequest("HEAD", r.base+"/v2/"+repo+"/blobs/"+b.digest, nil)
	resp, err := r.do(req)
	if err != nil {
		return fmt.Errorf("container registry: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	req, _ = http.NewRequest("POST", r.base+"/v2/"+repo+"/blobs/uploads/", nil)
	resp, err = r.do(req)
	if err != nil {
		return fmt.Errorf("container registry: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return registryErr("starting an upload", resp)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.Header.Get("Location") == "" {
		return errors.New("container registry: no upload address")
	}
	base, _ := url.Parse(r.base)
	loc = base.ResolveReference(loc)
	q := loc.Query()
	q.Set("digest", b.digest)
	loc.RawQuery = q.Encode()
	f, err := os.Open(b.path)
	if err != nil {
		return err
	}
	defer f.Close()
	req, _ = http.NewRequest("PUT", loc.String(), f)
	req.ContentLength = b.size
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err = r.do(req)
	if err != nil {
		return fmt.Errorf("container registry: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return registryErr("uploading "+b.digest[:19], resp)
	}
	return nil
}

// push uploads the image's blobs and tags its manifest repo:tag.
func (r *registryClient) push(repo, tag string, img *savedImage) error {
	if err := r.login(repo); err != nil {
		return err
	}
	type desc struct {
		MediaType string `json:"mediaType"`
		Size      int64  `json:"size"`
		Digest    string `json:"digest"`
	}
	m := struct {
		SchemaVersion int    `json:"schemaVersion"`
		MediaType     string `json:"mediaType"`
		Config        desc   `json:"config"`
		Layers        []desc `json:"layers"`
	}{2, mediaManifest, desc{mediaConfig, img.config.size, img.config.digest}, []desc{}}
	for i, l := range img.layers {
		if err := r.pushBlob(repo, l); err != nil {
			return err
		}
		m.Layers = append(m.Layers, desc{mediaLayer, l.size, l.digest})
		fmt.Printf("   layer %d/%d pushed (%.1f MB)\n", i+1, len(img.layers), float64(l.size)/1e6)
	}
	if err := r.pushBlob(repo, img.config); err != nil {
		return err
	}
	body, _ := json.Marshal(m)
	req, _ := http.NewRequest("PUT", r.base+"/v2/"+repo+"/manifests/"+tag, strings.NewReader(string(body)))
	req.Header.Set("Content-Type", mediaManifest)
	resp, err := r.do(req)
	if err != nil {
		return fmt.Errorf("container registry: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return registryErr("tagging "+repo+":"+tag, resp)
	}
	return nil
}
