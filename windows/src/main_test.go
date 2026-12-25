package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestParseTime(t *testing.T) {
	cases := map[string]float64{
		"0":        0,
		"10":       10,
		"12.5":     12.5,
		"05:10":    310,
		"1:02:03":  3723,
		"01:26:40": 5200,
		"01:39:30": 5970,
		"1h2m3s":   3723,
		"1h2m3.5s": 3723.5,
		"2m":       120,
		"30s":      30,
		"5:10,5":   310.5,
	}
	for input, want := range cases {
		got, err := parseTime(input)
		if err != nil {
			t.Fatalf("parseTime(%q) error: %v", input, err)
		}
		if math.Abs(got-want) > 0.001 {
			t.Fatalf("parseTime(%q) = %v, want %v", input, got, want)
		}
	}
	for _, bad := range []string{"", "abc", "1:70", "1:2:3:4", "-5"} {
		if _, err := parseTime(bad); err == nil {
			t.Fatalf("parseTime(%q) expected error", bad)
		}
	}
}

func TestProgressParsers(t *testing.T) {
	pct, ok := ffmpegProgress("frame=  100 fps= 50 q=28.0 size= 1kB time=00:00:05.50 bitrate= 1.5kbits/s speed=2x", 11)
	if !ok || pct != 50 {
		t.Fatalf("ffmpegProgress = %d, %v; want 50, true", pct, ok)
	}
	if _, ok := ffmpegProgress("some warning without progress", 10); ok {
		t.Fatal("ffmpegProgress matched non-progress line")
	}
	pct, ok = ytdlpProgress("[download]  42.3% of 10.00MiB at 1.00MiB/s ETA 00:05")
	if !ok || pct != 42 {
		t.Fatalf("ytdlpProgress = %d, %v; want 42, true", pct, ok)
	}
	if _, ok := ytdlpProgress("[info] Downloading video"); ok {
		t.Fatal("ytdlpProgress matched non-progress line")
	}
}

type testReporter struct {
	mu          sync.Mutex
	info        []string
	warns       []string
	stages      []string
	progress    []int
	commandLine []string
}

func (r *testReporter) Info(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.info = append(r.info, strings.TrimSpace(fmt.Sprintf(format, args...)))
}

func (r *testReporter) Warn(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.warns = append(r.warns, strings.TrimSpace(fmt.Sprintf(format, args...)))
}

func (r *testReporter) Stage(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stages = append(r.stages, text)
}

func (r *testReporter) Progress(percent int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.progress = append(r.progress, percent)
}

func (r *testReporter) CommandLine(stage, line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commandLine = append(r.commandLine, line)
}

func (r *testReporter) DirectOutput() bool { return false }

func TestRunPipelineCaptured(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	tmp := t.TempDir()
	sample := filepath.Join(tmp, "sample.mp4")
	cmd := exec.Command(
		"ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "4", "-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p",
		"-g", "48", "-keyint_min", "48", "-sc_threshold", "0",
		"-c:a", "aac", "-b:a", "96k", "-shortest", sample,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to generate sample: %v\n%s", err, out)
	}

	output := filepath.Join(tmp, "out.mp4")
	ro := &runOptions{
		sourceRaw:    sample,
		startRaw:     "1",
		endRaw:       "3.5",
		outputPath:   output,
		outDir:       tmp,
		profile:      "compact",
		maxHeight:    240,
		maxHeightSet: true,
	}
	rep := &testReporter{}
	res, err := runPipeline(context.Background(), ro, rep)
	if err != nil {
		t.Fatalf("runPipeline error: %v", err)
	}
	if res == nil || res.Output != output {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.Size <= 0 || !res.HasDuration || math.Abs(res.Duration-2.5) > 0.15 {
		t.Fatalf("unexpected result size/duration: %+v", res)
	}

	ffprobePath, ferr := findTool("ffprobe")
	if ferr != nil {
		t.Fatalf("ffprobe not found: %v", ferr)
	}
	probe, perr := probeMedia(ffprobePath, output)
	if perr != nil {
		t.Fatalf("probe output error: %v", perr)
	}
	if probe.height != 240 {
		t.Fatalf("output height = %d, want 240", probe.height)
	}

	rep.mu.Lock()
	defer rep.mu.Unlock()
	joinedInfo := strings.Join(rep.info, "\n")
	if !strings.Contains(joinedInfo, "Готово:") {
		t.Fatalf("no completion message in info log:\n%s", joinedInfo)
	}
	if len(rep.progress) == 0 {
		t.Fatal("expected progress events from captured ffmpeg output")
	}
	for _, line := range rep.commandLine {
		if strings.Contains(line, "time=") {
			t.Fatalf("ffmpeg progress line leaked into command output log: %q", line)
		}
	}
	if len(rep.stages) == 0 {
		t.Fatal("expected stage events")
	}
	if _, statErr := os.Stat(output); statErr != nil {
		t.Fatalf("output missing: %v", statErr)
	}
}
