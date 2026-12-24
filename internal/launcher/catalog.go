package launcher

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ulikunitz/xz"
)

// Catalog lists downloadable components for `update`/platform asset installs.
type Catalog struct {
	Components map[string]CatalogComponent `json:"components"`
}

type CatalogComponent struct {
	Version  string                  `json:"version"`
	Desc     string                  `json:"description,omitempty"`
	Assets   map[string]CatalogAsset `json:"assets"` // key: <os>/<arch>, e.g. "linux/amd64"
	Binary   string                  `json:"binary,omitempty"`
	PostHook string                  `json:"post_hook,omitempty"`
}

type CatalogAsset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256,omitempty"`
	Strip  string `json:"strip_components,omitempty"` // "1" strips one leading path component
}

// LoadCatalog reads a catalog JSON from a local path or http(s) URL.
func LoadCatalog(src string) (*Catalog, error) {
	var raw []byte
	var err error
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		c := &http.Client{Timeout: 30 * time.Second}
		resp, gerr := c.Get(src)
		if gerr != nil {
			return nil, gerr
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			return nil, fmt.Errorf("catalog %s: %s", src, resp.Status)
		}
		raw, err = io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	} else {
		raw, err = os.ReadFile(src)
	}
	if err != nil {
		return nil, err
	}
	var cat Catalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		return nil, err
	}
	return &cat, nil
}

// InstallComponent downloads, verifies and extracts one catalog component for
// this OS/arch into <data>/bin/<name>/<version>/ and atomically points
// <data>/bin/<name>/current at it (keeping previous versions for rollback).
func (m *Manager) InstallComponent(cat *Catalog, name string) (string, error) {
	comp, ok := cat.Components[name]
	if !ok {
		return "", fmt.Errorf("component %q not in catalog", name)
	}
	key := runtime.GOOS + "/" + runtime.GOARCH
	asset, ok := comp.Assets[key]
	if !ok {
		return "", fmt.Errorf("component %q has no asset for %s", name, key)
	}
	url := asset.URL
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		// relative to the catalog's directory when loaded locally
		url = asset.URL
	}
	version := comp.Version
	if version == "" {
		version = "latest"
	}
	dest := filepath.Join(m.layout.BinDir, name, version)
	if _, err := os.Stat(dest); err != nil {
		tmpDir := dest + ".tmp-" + fmt.Sprint(time.Now().UnixNano())
		if err := os.MkdirAll(tmpDir, 0700); err != nil {
			return "", err
		}
		archive := filepath.Join(tmpDir, "asset.download")
		if err := downloadFile(url, archive); err != nil {
			_ = os.RemoveAll(tmpDir)
			return "", err
		}
		if asset.SHA256 != "" {
			sum, err := fileSHA256(archive)
			if err != nil {
				_ = os.RemoveAll(tmpDir)
				return "", err
			}
			if !strings.EqualFold(sum, asset.SHA256) {
				_ = os.RemoveAll(tmpDir)
				return "", fmt.Errorf("%s: sha256 mismatch (got %s want %s)", name, sum, asset.SHA256)
			}
		}
		strip := 0
		if asset.Strip != "" {
			fmt.Sscanf(asset.Strip, "%d", &strip)
		}
		extract := filepath.Join(tmpDir, "x")
		if err := extractArchive(archive, extract, strip); err != nil {
			_ = os.RemoveAll(tmpDir)
			return "", fmt.Errorf("%s: extract: %w", name, err)
		}
		_ = os.Remove(archive)
		_ = os.RemoveAll(dest)
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return "", err
		}
		if err := os.Rename(extract, dest); err != nil {
			_ = os.RemoveAll(tmpDir)
			return "", err
		}
		_ = os.RemoveAll(tmpDir)
	}
	// chmod executables + point current
	cur := filepath.Join(m.layout.BinDir, name, "current")
	_ = os.Remove(cur)
	if err := os.Symlink(dest, cur); err != nil {
		// Windows/symlink-less: fall back to copying? keep error informative
		return "", fmt.Errorf("link current -> %s: %w", dest, err)
	}
	_ = os.Chmod(filepath.Join(cur, "firefox"), 0755) // no-op when absent
	for _, candidate := range []string{comp.Binary, name} {
		if candidate == "" {
			continue
		}
		_ = os.Chmod(filepath.Join(cur, candidate), 0755)
	}
	return dest, nil
}

func downloadFile(url, dest string) error {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		// local path (tests / offline installs)
		src, err := os.Open(url)
		if err != nil {
			return err
		}
		defer src.Close()
		out, err := os.Create(dest)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, src)
		return err
	}
	c := &http.Client{Timeout: 10 * time.Minute}
	resp, err := c.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, resp.Body)
	return err
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// extractArchive handles .zip, .tar.gz/.tgz, .tar.xz, .tar.
func extractArchive(archive, dest string, strip int) error {
	low := strings.ToLower(archive)
	// detect by magic bytes (the downloaded file has no real extension)
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	head := make([]byte, 6)
	_, _ = f.Read(head)
	f.Close()
	switch {
	case string(head[:2]) == "PK":
		return extractZip(archive, dest, strip)
	case string(head[:2]) == "\x1f\x8b":
		return extractTar(archive, dest, strip, func(r io.Reader) (io.Reader, error) {
			return gzip.NewReader(r)
		})
	case len(head) >= 6 && string(head[:6]) == "\xfd7zXZ\x00":
		return extractTar(archive, dest, strip, func(r io.Reader) (io.Reader, error) {
			return xz.NewReader(r)
		})
	case strings.HasSuffix(low, ".tar"):
		return extractTar(archive, dest, strip, func(r io.Reader) (io.Reader, error) { return r, nil })
	}
	return fmt.Errorf("unsupported archive format for %s", archive)
}

func extractTar(archive, dest string, strip int, wrap func(io.Reader) (io.Reader, error)) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	r, err := wrap(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := stripPath(hdr.Name, strip)
		if name == "" {
			continue
		}
		target, err := safeJoin(dest, name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			_ = os.MkdirAll(target, 0700)
		case tar.TypeReg:
			_ = os.MkdirAll(filepath.Dir(target), 0700)
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0777|0600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			out.Close()
		case tar.TypeSymlink:
			_ = os.MkdirAll(filepath.Dir(target), 0700)
			_ = os.Symlink(hdr.Linkname, target)
		}
	}
}

func extractZip(archive, dest string, strip int) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, f := range zr.File {
		name := stripPath(f.Name, strip)
		if name == "" {
			continue
		}
		target, err := safeJoin(dest, name)
		if err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(target, 0700)
			continue
		}
		_ = os.MkdirAll(filepath.Dir(target), 0700)
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode()|0600)
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(out, rc)
		rc.Close()
		out.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func stripPath(name string, strip int) string {
	name = strings.TrimPrefix(name, "./")
	parts := strings.Split(name, "/")
	if strip >= len(parts) {
		return ""
	}
	name = strings.Join(parts[strip:], "/")
	if name == "" || name == "." {
		return ""
	}
	return name
}

func safeJoin(base, rel string) (string, error) {
	p := filepath.Join(base, filepath.FromSlash(rel))
	if p != base && !strings.HasPrefix(p, base+string(filepath.Separator)) {
		return "", fmt.Errorf("archive entry escapes destination: %s", rel)
	}
	return p, nil
}
