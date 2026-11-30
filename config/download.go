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

func DownloadModel(variant string) error {
	return DownloadModelTo(variant, ModelsDir())
}

func DownloadModelTo(variant, destDir string) error {
	v, ok := ModelVariants[variant]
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
		if err := downloadFile(f.url, destPath); err != nil {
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
	}
	return n, err
}

func downloadFile(url, dest string) error {
	ctx, cancel := context.WithCancel(context.Background())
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

	slog.Info("download complete",
		"dest", dest,
		"bytes", written,
		"elapsed", time.Since(start).Round(time.Second))

	return nil
}
