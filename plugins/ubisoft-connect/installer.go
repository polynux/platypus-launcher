package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// The pinned Connect installer (Lutris `ubisoft-connect-latest` recipe),
// pinned 2026-11-17: download once, sha256sum it, delete it. To bump: fetch
// the new installer from the same URL, replace installerSHA256 and
// installerSize below, and note the date. Never check the binary itself into
// the repo.
const (
	installerURL    = "https://ubistatic3-a.akamaihd.net/orbit/launcher_installer/UbisoftConnectInstaller.exe"
	installerSHA256 = "50431349564846c751281be4b855e00cc6a6d9ffcb2f8ec88c6745a61ad0d4b8"
	installerSize   = 259083384 // bytes on 2026-11-17 (~247 MB)
	installerName   = "UbisoftConnectInstaller.exe"
)

// installerArgs is the silent install, per the Lutris recipe.
var installerArgs = []string{"/S"}

// Test-only pin overrides (see the package doc).
const (
	hookURL    = "PLATYPUS_UBISOFT_INSTALLER_URL"
	hookSHA256 = "PLATYPUS_UBISOFT_INSTALLER_SHA256"
	hookSize   = "PLATYPUS_UBISOFT_INSTALLER_SIZE"
)

// installerPin is the installer's URL, SHA-256 and size, test hooks first.
func installerPin() (string, string, int64) {
	u := os.Getenv(hookURL)
	if u == "" {
		u = installerURL
	}
	sum := os.Getenv(hookSHA256)
	if sum == "" {
		sum = installerSHA256
	}
	size := int64(installerSize)
	if s := os.Getenv(hookSize); s != "" {
		if n, err := strconv.ParseInt(pyStrip(s), 10, 64); err == nil {
			size = n
		}
	}
	return u, sum, size
}

func bumpMessage() *rpcError {
	return errorf(-32000, "the Ubisoft Connect installer failed its pin check "+
		"(the pin may need a bump: see this plugin's docstring)")
}

func sha256File(path string) (string, error) {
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

// installerClient bounds a stalled server, never a slow download (the
// installer is ~247 MB).
var installerClient = &http.Client{Transport: func() http.RoundTripper {
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultTransport
	}
	t = t.Clone()
	t.ResponseHeaderTimeout = 600 * time.Second
	return t
}()}

// download writes the URL's body to f; a non-2xx answer is an error.
func download(u string, f *os.File) error {
	resp, err := installerClient.Get(u)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		reason := strings.TrimSpace(strings.TrimPrefix(resp.Status, strconv.Itoa(resp.StatusCode)))
		return fmt.Errorf("HTTP Error %d: %s", resp.StatusCode, reason)
	}
	_, err = io.Copy(f, resp.Body)
	return err
}

// fetchInstaller is the pinned installer under PLATYPUS_PLUGIN_DATA,
// downloading and verifying it as needed. A complete verified file is kept
// across restarts; each download goes to a unique temp file.
func fetchInstaller() (string, error) {
	u, sum, size := installerPin()
	if err := os.MkdirAll(dataDir(), 0o755); err != nil {
		return "", err
	}
	cached := pyJoin(dataDir(), installerName)
	if fi, err := os.Stat(cached); err == nil && fi.Mode().IsRegular() && fi.Size() == size {
		if got, err := sha256File(cached); err == nil && got == sum {
			return cached, nil
		}
	}
	tmp, err := os.CreateTemp(dataDir(), installerName+".*")
	if err != nil {
		return "", err
	}
	err = download(u, tmp)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", errorf(-32000, "couldn't download the Ubisoft Connect installer: "+err.Error())
	}
	if err := verify(tmp.Name(), sum, size); err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	if err := os.Rename(tmp.Name(), cached); err != nil {
		os.Remove(tmp.Name())
		return "", errorf(-32000, "couldn't download the Ubisoft Connect installer: "+err.Error())
	}
	return cached, nil
}

// verify checks a download against the pin: a size or SHA-256 mismatch is
// the bump message, a read failure a download error.
func verify(path, sum string, size int64) error {
	fi, err := os.Stat(path)
	if err != nil {
		return errorf(-32000, "couldn't download the Ubisoft Connect installer: "+err.Error())
	}
	if fi.Size() != size {
		return bumpMessage()
	}
	got, err := sha256File(path)
	if err != nil {
		return errorf(-32000, "couldn't download the Ubisoft Connect installer: "+err.Error())
	}
	if got != sum {
		return bumpMessage()
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// hostOf is the URL's network location (user info included), or the URL
// itself when it has none.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	if u.User != nil {
		return u.User.String() + "@" + u.Host
	}
	return u.Host
}

// floorDiv is integer division rounding down, negative sizes included.
func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

type installerSpec struct {
	Exe     string   `json:"exe"`
	Args    []string `json:"args"`
	Size    int64    `json:"size"`
	Confirm string   `json:"confirm"`
}

// clientSetup is the Connect installer spec the core runs (protocol 1.20).
// jobId is empty when the core only inspects the spec: it answers the same
// either way.
//
// The download is cached under PLATYPUS_PLUGIN_DATA (kept across restarts,
// hash-verified) and copied into the client prefix for the run: the spec's
// exe must validate inside the prefix. The copy stays in the prefix: the
// protocol gives the plugin no post-setup callback. The Lutris recipe also
// applies winetricks d3dcompiler_43 + corefonts and disables the overlay;
// nothing applies those yet (see the README).
func clientSetup(p params) (any, error) {
	prefix := p.str("prefix")
	if !strings.HasPrefix(prefix, "/") {
		return nil, errorf(-32602, "invalid params: prefix is required")
	}
	cached, err := fetchInstaller()
	if err != nil {
		return nil, err
	}
	// Prefer whichever drive layout already exists.
	destDir := pyJoin(existingDrive(prefix), "platypus-ubisoft")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, err
	}
	dest := pyJoin(destDir, installerName)
	if err := copyFile(cached, dest); err != nil {
		return nil, err
	}
	if err := rememberPrefix(prefix); err != nil {
		return nil, err
	}
	fi, err := os.Stat(dest)
	if err != nil {
		return nil, err
	}
	u, _, size := installerPin()
	confirm := fmt.Sprintf("This downloads the Ubisoft Connect installer "+
		"(~%d MB) from %s and runs it silently "+
		"(/S) in Platypus's managed prefix. "+
		"Sign into Ubisoft Connect when it opens.", floorDiv(size, 1<<20), hostOf(u))
	return installerSpec{Exe: dest, Args: installerArgs, Size: fi.Size(), Confirm: confirm}, nil
}
