package fxbin

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"fx-desktop/internal/brand"
	"fx-desktop/internal/cmdlimit"
)

// maxVersionBytes is the capture budget for `fx --version` and the help
// fallback. It is intentionally small: a version line that does not fit is
// an error, not a prompt to read the rest of the stream.
const maxVersionBytes = 8 << 10

const (
	maxReleaseJSONBytes     = 4 << 20
	maxArchiveBytes         = 256 << 20
	maxExtractedBinaryBytes = 512 << 20
)

const (
	githubLatestAPI = "https://api.github.com/repos/vercel-labs/fx/releases/latest"
	installDirName  = ".local/bin"
)

// releaseLatestURL is the GitHub releases API endpoint (overridable in tests).
var releaseLatestURL = githubLatestAPI

// installHTTPClient when non-nil is used for Install downloads (tests).
var installHTTPClient *http.Client

// ResolvePath finds the fx executable.
func ResolvePath() (string, error) {
	if override := strings.TrimSpace(os.Getenv("FX_DESKTOP_FX_PATH")); override != "" {
		st, err := os.Stat(override)
		if err != nil || st.IsDir() {
			return "", fmt.Errorf("FX_DESKTOP_FX_PATH is not a file: %s", override)
		}
		if !IsExecutable(override, st) {
			return "", fmt.Errorf("FX_DESKTOP_FX_PATH is not executable: %s", override)
		}
		return override, nil
	}
	if p, err := exec.LookPath("fx"); err == nil {
		if st, statErr := os.Stat(p); statErr == nil && IsExecutable(p, st) {
			return p, nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	for _, rel := range []string{filepath.Join(installDirName, "fx"), filepath.Join("bin", "fx")} {
		candidate := filepath.Join(home, rel)
		if st, err := os.Stat(candidate); err == nil && IsExecutable(candidate, st) {
			return candidate, nil
		}
	}
	return "", errors.New("fx not found; install it from https://fx.sh or use Install")
}

// Overridden reports whether FX_DESKTOP_FX_PATH names the executable. An
// explicit override is the user's choice of binary and is never replaced by
// another candidate.
func Overridden() bool { return strings.TrimSpace(os.Getenv("FX_DESKTOP_FX_PATH")) != "" }

// ManagedPath is the fx that Install writes, when one is on disk. It does
// not create the directory.
func ManagedPath() (string, bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	path := filepath.Join(home, installDirName, "fx")
	if st, err := os.Stat(path); err == nil && IsExecutable(path, st) {
		return path, true
	}
	return "", false
}

// ResolvePathAvoiding is ResolvePath for a caller that already found some
// candidates unrunnable. ResolvePath prefers PATH to the managed install, so
// a damaged fx on PATH was resolved again after a successful Install: the
// repair wrote a working binary the app never used. When the resolved path
// is one to avoid and the managed binary is a different file that is not
// itself to be avoided, that one is returned. With no such alternative the
// resolved path is returned unchanged, and an explicit override always is.
func ResolvePathAvoiding(unrunnable ...string) (string, error) {
	path, err := ResolvePath()
	if err != nil || Overridden() || !contains(unrunnable, path) {
		return path, err
	}
	if managed, ok := ManagedPath(); ok && managed != path && !contains(unrunnable, managed) {
		return managed, nil
	}
	return path, nil
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// Version runs a bounded, read-only version query. It must still be called
// off the UI thread: even a healthy CLI can take time to start.
func Version(fxPath string) (string, error) {
	return VersionContext(context.Background(), fxPath)
}

// VersionContext shares one deadline across --version and the help fallback.
// WaitDelay also bounds inherited output pipes: killing a wrapper does not
// necessarily close stdout held by one of its children.
func VersionContext(parent context.Context, fxPath string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	query := func(arg string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, fxPath, arg)
		cmd.WaitDelay = 100 * time.Millisecond
		// A version line is short. Overflow is not a reason to fall through
		// to an unbounded help dump, and it does not mean the binary is
		// permanently unusable.
		out, err := cmdlimit.Output(cmd, maxVersionBytes, 32<<10)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return out, err
	}
	out, err := query("--version")
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay) || errors.Is(err, cmdlimit.ErrTooLarge) {
			return "", err
		}
		// Only fall back to `fx help` when fx itself ran and rejected --version
		// with a positive exit code. Spawn failures (missing binary, bad exec
		// format, killed by signal) must not spawn a second failing process.
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() <= 0 {
			return "", err
		}
		// Some builds only expose version via help.
		out, err = query("help")
		if err != nil {
			return "", err
		}
		for _, line := range strings.Split(string(out), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(strings.ToLower(line), "fx ") || strings.Contains(line, "v0.") {
				return line, nil
			}
		}
		return strings.TrimSpace(string(out)), nil
	}
	return strings.TrimSpace(string(out)), nil
}

// Unrunnable reports whether err means the executable could not be used at
// all, as opposed to a CLI that did not answer in time.
//
// A version query that times out says nothing about the binary: fx can be
// slow to start on a cold cache. A binary the OS refused to run — killed
// before it got going because its code signature is invalid, not an
// executable format, not executable — will never work, and the caller needs
// to tell the user instead of letting every session fail silently.
func Unrunnable(err error) bool {
	if err == nil {
		return false
	}
	// A deadline or cancellation is transient: keep using the binary.
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	// WaitDelay fires when a killed process left a child holding the
	// output pipe. The binary's own state is still unknown.
	if errors.Is(err, exec.ErrWaitDelay) {
		return false
	}
	// An oversized version stream says nothing about whether the binary runs.
	if errors.Is(err, cmdlimit.ErrTooLarge) {
		return false
	}
	return true
}

type ghRelease struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

func platformAsset() (string, error) {
	var goos, arch string
	switch runtime.GOOS {
	case "darwin":
		goos = "macos"
	case "linux":
		goos = "linux"
	default:
		return "", fmt.Errorf("fx does not support %s", runtime.GOOS)
	}
	switch runtime.GOARCH {
	case "arm64":
		arch = "aarch64"
	case "amd64":
		arch = "x86_64"
	default:
		return "", fmt.Errorf("unsupported architecture %s", runtime.GOARCH)
	}
	return fmt.Sprintf("fx-%s-%s.tar.gz", goos, arch), nil
}

// InstallDir is ~/.local/bin where official installer places fx.
func InstallDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, installDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

// InstallTarget is the path Install writes to.
func InstallTarget() (string, error) {
	dir, err := InstallDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "fx"), nil
}

// Install downloads the latest fx release binary for this platform.
//
// The install is atomic. The archive is downloaded to a temporary file, its
// digest is checked against the release's published .sha256, and the binary
// is extracted to a temporary file that is renamed over the target only once
// it is complete. A download that dies halfway therefore leaves the
// previously working CLI untouched instead of replacing it with a truncated
// file that macOS refuses to execute (SIGKILL, Code Signature Invalid).
func Install(ctx context.Context) (string, error) {
	assetName, err := platformAsset()
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseLatestURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", brand.Name)
	resp, err := installDo(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub API: %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseJSONBytes+1))
	if err != nil {
		return "", err
	}
	if len(body) > maxReleaseJSONBytes {
		return "", fmt.Errorf("GitHub API response exceeds %d bytes", maxReleaseJSONBytes)
	}
	var rel ghRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return "", err
	}
	var downloadURL string
	for _, a := range rel.Assets {
		if a.Name == assetName {
			downloadURL = a.URL
			break
		}
	}
	if downloadURL == "" {
		return "", fmt.Errorf("release asset %q not found", assetName)
	}
	target, err := InstallTarget()
	if err != nil {
		return "", err
	}
	archivePath, archiveDigest, err := downloadArchive(ctx, downloadURL, target)
	if err != nil {
		return "", err
	}
	defer os.Remove(archivePath)
	if err := verifyChecksumDigest(ctx, downloadURL, assetName, archiveDigest); err != nil {
		return "", err
	}
	if err := extractFxBinary(archivePath, target); err != nil {
		return "", err
	}
	return target, nil
}

// downloadArchive streams the release asset to a temporary file next to the
// install target while computing its SHA-256 digest in one pass. The temporary
// file is removed on failure.
func downloadArchive(ctx context.Context, downloadURL, target string) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", brand.Name)
	resp, err := installDo(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("download: %s", resp.Status)
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), "fx-download-*")
	if err != nil {
		return "", "", err
	}
	tmpPath := tmp.Name()
	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, maxArchiveBytes+1))
	if err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return "", "", err
	}
	if written > maxArchiveBytes {
		tmp.Close()
		os.Remove(tmpPath)
		return "", "", fmt.Errorf("download exceeds %d bytes", maxArchiveBytes)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return "", "", err
	}
	return tmpPath, hex.EncodeToString(h.Sum(nil)), nil
}

// verifyChecksum compares the downloaded archive against the digest the
// release publishes next to it. The digest is the only way to tell a
// complete download from a truncated one before the binary is replaced.
//
// A release that publishes no digest still installs: the check is a guard
// against corruption, not a new requirement that upstream could break.
func verifyChecksum(ctx context.Context, downloadURL, assetName, archivePath string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("checksum: %w", err)
	}
	return verifyChecksumDigest(ctx, downloadURL, assetName, hex.EncodeToString(h.Sum(nil)))
}

func verifyChecksumDigest(ctx context.Context, downloadURL, assetName, got string) error {
	digestURL := downloadURL + ".sha256"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, digestURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", brand.Name)
	resp, err := installDo(req)
	if err != nil {
		return fmt.Errorf("checksum: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusGone:
		// No published digest: nothing to compare against.
		return nil
	default:
		// A digest that could not be fetched is not a release without one.
		// A transport error already stops the install; a refused or failed
		// request must not be the one case that installs unverified.
		return fmt.Errorf("checksum: %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if err != nil {
		return fmt.Errorf("checksum: %w", err)
	}
	want, err := parseChecksum(string(body))
	if err != nil {
		return err
	}
	if !strings.EqualFold(got, want) {
		return fmt.Errorf("checksum mismatch for %s: got %s, want %s", assetName, got, want)
	}
	return nil
}

// parseChecksum reads the hex digest from a sha256sum-style line. The file
// holds "<digest>  <name>"; only the digest is needed.
func parseChecksum(text string) (string, error) {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		field := strings.Fields(line)
		if len(field) == 0 {
			continue
		}
		digest := field[0]
		if len(digest) != sha256.Size*2 {
			continue
		}
		if _, err := hex.DecodeString(digest); err != nil {
			continue
		}
		return digest, nil
	}
	return "", errors.New("checksum: no sha256 digest found")
}

// extractFxBinary extracts the fx member from the archive to dest.
//
// The member is written to a temporary file next to dest and renamed into
// place only after the whole member has been read. Writing straight to dest
// truncated a working CLI whenever the download failed part-way through.
func extractFxBinary(archivePath, dest string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := filepath.Base(hdr.Name)
		if name != "fx" {
			continue
		}
		if hdr.Size < 0 || hdr.Size > maxExtractedBinaryBytes {
			return fmt.Errorf("extract fx: member size %d exceeds limit %d", hdr.Size, maxExtractedBinaryBytes)
		}
		out, err := os.CreateTemp(filepath.Dir(dest), ".fx-extract-*")
		if err != nil {
			return err
		}
		outPath := out.Name()
		defer os.Remove(outPath)
		// io.Copy reports the error when the member ends before the size
		// the header promised, so a short payload is never installed.
		written, err := io.Copy(out, io.LimitReader(tr, maxExtractedBinaryBytes+1))
		if err != nil {
			out.Close()
			return fmt.Errorf("extract fx: %w", err)
		}
		if written > maxExtractedBinaryBytes {
			out.Close()
			return fmt.Errorf("extract fx: member exceeds %d bytes", maxExtractedBinaryBytes)
		}
		if written != hdr.Size {
			out.Close()
			return fmt.Errorf("extract fx: got %d bytes, want %d", written, hdr.Size)
		}
		// Drain the remaining gzip stream to EOF and verify gzip trailer
		// (CRC32 + ISIZE) before replacing the installed binary.
		drained, err := io.Copy(io.Discard, io.LimitReader(gz, maxExtractedBinaryBytes+1))
		if err != nil {
			out.Close()
			return fmt.Errorf("extract fx: verify archive: %w", err)
		}
		if drained > maxExtractedBinaryBytes {
			out.Close()
			return fmt.Errorf("extract fx: trailing archive data exceeds %d bytes", maxExtractedBinaryBytes)
		}
		if err := gz.Close(); err != nil {
			out.Close()
			return fmt.Errorf("extract fx: verify archive: %w", err)
		}
		if err := out.Chmod(0o755); err != nil {
			out.Close()
			return err
		}
		if err := out.Sync(); err != nil {
			out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		// Rename over the target: the swap is atomic on the same
		// filesystem, so the old binary stays usable until the new one
		// is complete on disk.
		if err := os.Rename(outPath, dest); err != nil {
			return err
		}
		return nil
	}
	return errors.New("fx binary not found in archive")
}

// Upgrade runs `fx upgrade`.
func Upgrade(ctx context.Context, fxPath string) error {
	cmd := exec.CommandContext(ctx, fxPath, "upgrade")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// ReleaseAssetName exposes the expected tarball name (for tests).
func ReleaseAssetName() (string, error) { return platformAsset() }

var defaultInstallHTTPClient = &http.Client{Timeout: DefaultHTTPTimeout}

func installDo(req *http.Request) (*http.Response, error) {
	if installHTTPClient != nil {
		return installHTTPClient.Do(req)
	}
	return defaultInstallHTTPClient.Do(req)
}

// DefaultHTTPTimeout for install operations.
const DefaultHTTPTimeout = 5 * time.Minute
