package config

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const downloadLogInterval = 15 * time.Second

const progressReportInterval = 500 * time.Millisecond

var downloadIdleTimeout = 2 * time.Minute

var downloadClient = &http.Client{
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		ExpectContinueTimeout: 5 * time.Second,
	},
}

// probeClient is used for HEAD requests that check whether a local model file
// still matches the size published by the host. It is deliberately short so a
// model switch never waits long for an unreachable network.
var probeClient = &http.Client{Timeout: 10 * time.Second}

// DownloadProgress receives the number of bytes written so far and the total
// reported by the server (0 when unknown).
type DownloadProgress func(written, total int64)

// DownloadModel downloads the variant into the configured models directory.
func DownloadModel(variant string) error {
	return DownloadModelTo(variant, ModelsDir())
}

// DownloadModelWithProgress downloads the variant into the configured models
// directory, reporting progress while the bytes arrive.
func DownloadModelWithProgress(variant string, progress DownloadProgress) error {
	return downloadModelTo(variant, ModelsDir(), progress)
}

// DownloadModelWithProgressCtx is DownloadModelWithProgress with a caller
// deadline: the request is cancelled when ctx expires, so a model switch
// with an overall timeout cannot hang forever on a stalled host.
func DownloadModelWithProgressCtx(ctx context.Context, variant string, progress DownloadProgress) error {
	return downloadModelToCtx(ctx, variant, ModelsDir(), progress)
}

// DownloadModelTo downloads the variant into destDir.
func DownloadModelTo(variant, destDir string) error {
	return downloadModelTo(variant, destDir, nil)
}

func downloadModelTo(variant, destDir string, progress DownloadProgress) error {
	return downloadModelToCtx(context.Background(), variant, destDir, progress)
}

func downloadModelToCtx(ctx context.Context, variant, destDir string, progress DownloadProgress) error {
	v, ok := ModelVariantFor(variant)
	if !ok {
		return fmt.Errorf("unknown model variant %q", variant)
	}

	if err := os.MkdirAll(destDir, 0775); err != nil {
		return fmt.Errorf("create models directory %s: %w", destDir, err)
	}

	modelDir := filepath.Join(destDir, v.ModelFile)
	if err := os.MkdirAll(modelDir, 0775); err != nil {
		return fmt.Errorf("create model directory %s: %w", modelDir, err)
	}

	type fileSpec struct{ name, url string }
	files := []fileSpec{{v.ModelFile, v.BaseURL + "/" + v.ModelFile}}
	if v.MMProjFile != "" {
		files = append(files, fileSpec{v.MMProjFile, v.BaseURL + "/" + v.MMProjFile})
	}

	for _, f := range files {
		destPath := filepath.Join(modelDir, f.name)
		if _, err := os.Stat(destPath); err == nil {
			continue
		}
		if err := downloadFileWithProgressCtx(ctx, f.url, destPath, progress); err != nil {
			return fmt.Errorf("downloading %s: %w", f.name, err)
		}
	}

	return nil
}

type downloadReader struct {
	r        io.Reader
	url      string
	start    time.Time
	lastLog  time.Time
	read     int64
	total    int64
	progress DownloadProgress
	lastSeen time.Time
	watchdog *time.Timer
}

func (d *downloadReader) Read(p []byte) (int, error) {
	n, err := d.r.Read(p)
	if n > 0 {
		d.read += int64(n)
		d.watchdog.Reset(downloadIdleTimeout)
		if time.Since(d.lastLog) >= downloadLogInterval {
			d.lastLog = time.Now()
			slog.Info("download progress",
				"url", d.url,
				"bytes", d.read,
				"elapsed", time.Since(d.start).Round(time.Second))
		}
		if d.progress != nil && time.Since(d.lastSeen) >= progressReportInterval {
			d.lastSeen = time.Now()
			d.progress(d.read, d.total)
		}
	}
	return n, err
}

func downloadFileWithProgress(url, dest string, progress DownloadProgress) error {
	return downloadFileWithProgressCtx(context.Background(), url, dest, progress)
}

func downloadFileWithProgressCtx(parent context.Context, url, dest string, progress DownloadProgress) error {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}

	start := time.Now()
	slog.Info("download starting", "url", url, "dest", dest)

	resp, err := downloadClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("bad status: %s", resp.Status)
	}

	if resp.ContentLength > 0 {
		slog.Info("download size", "url", url, "bytes", resp.ContentLength)
	}

	watchdog := time.AfterFunc(downloadIdleTimeout, func() {
		slog.Error("download stalled, aborting", "url", url, "idle", downloadIdleTimeout.String())
		cancel()
	})
	defer watchdog.Stop()

	reader := &downloadReader{
		r:        resp.Body,
		url:      url,
		start:    start,
		lastLog:  start,
		lastSeen: start,
		total:    resp.ContentLength,
		progress: progress,
		watchdog: watchdog,
	}

	tmp := dest + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}

	written, err := io.Copy(out, reader)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		if parent.Err() != nil {
			return fmt.Errorf("download cancelled: %w", err)
		}
		if ctx.Err() != nil {
			return fmt.Errorf("stalled for more than %s: %w", downloadIdleTimeout, err)
		}
		return err
	}

	if resp.ContentLength > 0 && written != resp.ContentLength {
		os.Remove(tmp)
		return fmt.Errorf("incomplete download: got %d bytes, want %d", written, resp.ContentLength)
	}

	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return err
	}

	if progress != nil {
		progress(written, written)
	}

	slog.Info("download complete",
		"dest", dest,
		"bytes", written,
		"elapsed", time.Since(start).Round(time.Second))

	return nil
}

// remoteFileSize asks the download host for the size of a file. It returns 0
// when the server does not advertise one.
func remoteFileSize(url string) (int64, error) {
	req, err := http.NewRequest(http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}

	resp, err := probeClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("bad status: %s", resp.Status)
	}

	return resp.ContentLength, nil
}

// RepairModel re-downloads the variant when one of its local files is missing
// or does not match the size advertised by the host. It reports whether a
// re-download was attempted.
//
// A model file from an older release could be left truncated by an interrupted
// download that wrote straight to the final path; such a file is never picked
// up again by downloadModelTo because it already exists, so the model fails to
// load on every attempt. RepairModel is the escape hatch for that case.
func RepairModel(variant string, progress DownloadProgress) (bool, error) {
	return RepairModelCtx(context.Background(), variant, progress)
}

// RepairModelCtx is RepairModel with a caller deadline for the re-download.
func RepairModelCtx(ctx context.Context, variant string, progress DownloadProgress) (bool, error) {
	v, ok := ModelVariantFor(variant)
	if !ok {
		return false, fmt.Errorf("unknown model variant %q", variant)
	}

	files := []string{v.ModelFile}
	if v.MMProjFile != "" {
		files = append(files, v.MMProjFile)
	}

	for _, f := range files {
		if fileComplete(ResolveModelPath(v, f), v.BaseURL+"/"+f) {
			continue
		}

		slog.Warn("model files do not match the published size, downloading again",
			"model", variant, "file", f)

		if err := os.RemoveAll(filepath.Join(ModelsDir(), v.ModelFile)); err != nil {
			return false, fmt.Errorf("remove broken model %s: %w", variant, err)
		}
		return true, DownloadModelWithProgressCtx(ctx, variant, progress)
	}

	return false, nil
}

// fileComplete reports whether path exists with a non-zero size and, when the
// host advertises a size, matches it. A file whose size cannot be checked
// (offline, or a host without Content-Length) counts as complete.
func fileComplete(path, url string) bool {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() || fi.Size() == 0 {
		return false
	}

	size, err := remoteFileSize(url)
	if err != nil || size <= 0 {
		return true
	}

	return fi.Size() == size
}
