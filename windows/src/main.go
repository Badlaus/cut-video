package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	urlpath "path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const version = "1.4"

type clipError struct {
	msg string
}

func (e *clipError) Error() string { return e.msg }

func clipErrorf(format string, args ...any) error {
	return &clipError{msg: fmt.Sprintf(format, args...)}
}

// reporter принимает сообщения и прогресс от ядра программы.
// CLI выводит всё в stdout/stderr, GUI обновляет окно.
type reporter interface {
	Info(format string, args ...any)
	Warn(format string, args ...any)
	Stage(text string)
	Progress(percent int) // 0..100, -1 — этап без известного процента
	CommandLine(stage, line string)
	DirectOutput() bool // true: дочерние процессы пишут прямо в консоль
}

type cliReporter struct{}

func (cliReporter) Info(format string, args ...any) {
	fmt.Fprintln(os.Stdout, fmt.Sprintf(format, args...))
}
func (cliReporter) Warn(format string, args ...any) {
	fmt.Fprintln(os.Stderr, fmt.Sprintf(format, args...))
}
func (cliReporter) Stage(string)               {}
func (cliReporter) Progress(int)               {}
func (cliReporter) CommandLine(string, string) {}
func (cliReporter) DirectOutput() bool         { return true }

type runResult struct {
	Output      string
	Size        int64
	Duration    float64
	HasDuration bool
}

var baseDir = func() string {
	exe, err := os.Executable()
	if err == nil {
		if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
			exe = resolved
		}
		return filepath.Dir(exe)
	}
	wd, _ := os.Getwd()
	return wd
}()

var (
	suffixTimeRe  = regexp.MustCompile(`^(?:(\d+(?:\.\d+)?)h)?(?:(\d+(?:\.\d+)?)m)?(?:(\d+(?:\.\d+)?)s)?$`)
	invalidNameRe = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]+`)
	stripIDRe     = regexp.MustCompile(`\s*\[[^\]]*\]\s*$`)
	percentEnvRe  = regexp.MustCompile(`%([^%]+)%`)
	bbbPlaybackRe = regexp.MustCompile(`^/playback/presentation/2\.3/([^/]+)/?$`)
	bbbDirectRe   = regexp.MustCompile(`^/bbb-dl/[^/]+\.mp4$`)
	httpClient    = &http.Client{Timeout: 15 * time.Second}
)

type encodeDefaults struct {
	crf          int
	preset       string
	audioBitrate string
	maxHeight    int
}

var (
	compactDefaults  = encodeDefaults{crf: 28, preset: "veryfast", audioBitrate: "96k", maxHeight: 480}
	standardDefaults = encodeDefaults{crf: 20, preset: "medium", audioBitrate: "192k", maxHeight: 0}
	validPresets     = map[string]bool{
		"ultrafast": true, "superfast": true, "veryfast": true, "faster": true,
		"fast": true, "medium": true, "slow": true, "slower": true,
		"veryslow": true, "placebo": true,
	}
)

// ---------- время и имена ----------

func parseTime(raw string) (float64, error) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, ",", "."))
	if s == "" {
		return 0, clipErrorf("Пустое значение времени.")
	}
	const hint = "Используйте SS, MM:SS, HH:MM:SS или 1h2m3s."
	if strings.Contains(s, ":") {
		parts := strings.Split(s, ":")
		if len(parts) != 2 && len(parts) != 3 {
			return 0, clipErrorf("Не удалось разобрать время %q. %s", raw, hint)
		}
		nums := make([]float64, len(parts))
		for i, part := range parts {
			v, err := strconv.ParseFloat(part, 64)
			if err != nil {
				return 0, clipErrorf("Не удалось разобрать время %q. %s", raw, hint)
			}
			nums[i] = v
		}
		for _, v := range nums {
			if v < 0 {
				return 0, clipErrorf("Отрицательное время: %q.", raw)
			}
		}
		for _, v := range nums[1:] {
			if v >= 60 {
				return 0, clipErrorf("Минуты и секунды должны быть меньше 60: %q.", raw)
			}
		}
		if len(nums) == 2 {
			return nums[0]*60 + nums[1], nil
		}
		return nums[0]*3600 + nums[1]*60 + nums[2], nil
	}

	m := suffixTimeRe.FindStringSubmatch(strings.ToLower(s))
	if m != nil && (m[1] != "" || m[2] != "" || m[3] != "") {
		total := 0.0
		if m[1] != "" {
			v, _ := strconv.ParseFloat(m[1], 64)
			total += v * 3600
		}
		if m[2] != "" {
			v, _ := strconv.ParseFloat(m[2], 64)
			total += v * 60
		}
		if m[3] != "" {
			v, _ := strconv.ParseFloat(m[3], 64)
			total += v
		}
		return total, nil
	}

	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, clipErrorf("Не удалось разобрать время %q. %s", raw, hint)
	}
	if v < 0 {
		return 0, clipErrorf("Отрицательное время: %q.", raw)
	}
	return v, nil
}

func formatHMS(seconds float64) string {
	totalMs := int64(math.Round(seconds * 1000))
	if totalMs < 0 {
		totalMs = 0
	}
	ms := totalMs % 1000
	totalS := totalMs / 1000
	base := fmt.Sprintf("%02d:%02d:%02d", totalS/3600, (totalS/60)%60, totalS%60)
	if ms != 0 {
		base += fmt.Sprintf(".%03d", ms)
	}
	return base
}

func formatForFilename(seconds float64) string {
	totalMs := int64(math.Round(seconds * 1000))
	if totalMs < 0 {
		totalMs = 0
	}
	ms := totalMs % 1000
	totalS := totalMs / 1000
	base := fmt.Sprintf("%02d-%02d-%02d", totalS/3600, (totalS/60)%60, totalS%60)
	if ms != 0 {
		base += fmt.Sprintf(".%03d", ms)
	}
	return base
}

func sanitizeFilename(name string, maxLen int) string {
	name = invalidNameRe.ReplaceAllString(name, " ")
	name = strings.Join(strings.Fields(name), " ")
	name = strings.Trim(name, " .")
	runes := []rune(name)
	if len(runes) > maxLen {
		runes = runes[:maxLen]
	}
	name = strings.Trim(string(runes), " .")
	if name == "" {
		return "clip"
	}
	return name
}

func humanSize(size int64) string {
	units := []string{"Б", "КБ", "МБ", "ГБ", "ТБ"}
	v := float64(size)
	for i, unit := range units {
		if v < 1024 || i == len(units)-1 {
			if i == 0 {
				return fmt.Sprintf("%d %s", int64(v), unit)
			}
			return fmt.Sprintf("%.1f %s", v, unit)
		}
		v /= 1024
	}
	return fmt.Sprintf("%d Б", size)
}

func expandUserPath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.Trim(p, "\"'")
	p = percentEnvRe.ReplaceAllStringFunc(p, func(m string) string {
		name := m[1 : len(m)-1]
		if v, ok := os.LookupEnv(name); ok {
			return v
		}
		return m
	})
	p = os.ExpandEnv(p)
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func samePath(a, b string) bool {
	aa, err := filepath.Abs(a)
	if err != nil {
		aa = a
	}
	bb, err := filepath.Abs(b)
	if err != nil {
		bb = b
	}
	aa = filepath.Clean(aa)
	bb = filepath.Clean(bb)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(aa, bb)
	}
	return aa == bb
}

func sourceStem(source string, isLocal bool) string {
	var raw string
	if isLocal {
		base := filepath.Base(source)
		raw = strings.TrimSuffix(base, filepath.Ext(base))
	} else if u, err := url.Parse(source); err == nil {
		last := urlpath.Base(strings.TrimRight(u.Path, "/"))
		if last == "" || last == "." || last == "/" {
			raw = u.Host
		} else {
			raw = strings.TrimSuffix(last, urlpath.Ext(last))
		}
	}
	clean := strings.TrimSpace(stripIDRe.ReplaceAllString(raw, ""))
	if clean == "" {
		clean = raw
	}
	return sanitizeFilename(clean, 140)
}

// ---------- источники, URL и BigBlueButton ----------

func resolveLocalSource(value string) (string, bool, error) {
	raw := strings.TrimSpace(strings.Trim(value, "\"'"))
	if strings.HasPrefix(strings.ToLower(raw), "file://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", false, clipErrorf("Некорректная ссылка file://: %v", err)
		}
		p, _ := url.PathUnescape(u.Path)
		if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		p = filepath.FromSlash(p)
		if st, serr := os.Stat(p); serr == nil && !st.IsDir() {
			if abs, aerr := filepath.Abs(p); aerr == nil {
				return abs, true, nil
			}
			return p, true, nil
		}
		return "", false, clipErrorf("Локальный файл не найден: %s", p)
	}

	expanded := expandUserPath(raw)
	if st, err := os.Stat(expanded); err == nil {
		if st.IsDir() {
			return "", false, clipErrorf("Это не файл: %s", expanded)
		}
		if abs, aerr := filepath.Abs(expanded); aerr == nil {
			return abs, true, nil
		}
		return expanded, true, nil
	}
	if strings.Contains(raw, "://") {
		return "", false, nil
	}
	return "", false, clipErrorf("Файл не найден, и это не похоже на ссылку: %s", value)
}

func mediaTypeLooks(header string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.Split(header, ";")[0]))
	return strings.HasPrefix(ct, "video/") || strings.HasPrefix(ct, "audio/") ||
		ct == "application/octet-stream" || ct == "binary/octet-stream"
}

// urlMediaInfo проверяет, что по URL отдаётся медиафайл, и поддерживает ли
// сервер Range-запросы (нужны, чтобы ffmpeg читал только выбранный фрагмент).
func urlMediaInfo(target string) (ok bool, rangeOK bool) {
	do := func(method, rangeHeader string) (*http.Response, error) {
		req, err := http.NewRequest(method, target, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36")
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Accept-Encoding", "identity")
		if rangeHeader != "" {
			req.Header.Set("Range", rangeHeader)
		}
		return httpClient.Do(req)
	}

	headMediaOK := false
	if resp, err := do(http.MethodHead, ""); err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK && mediaTypeLooks(resp.Header.Get("Content-Type")) {
			headMediaOK = true
			if strings.Contains(strings.ToLower(resp.Header.Get("Accept-Ranges")), "bytes") {
				return true, true
			}
		} else if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusNotImplemented {
			return false, false
		}
	}
	if resp, err := do(http.MethodGet, "bytes=0-0"); err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusPartialContent && mediaTypeLooks(resp.Header.Get("Content-Type")) {
			return true, true
		}
		if resp.StatusCode == http.StatusOK && mediaTypeLooks(resp.Header.Get("Content-Type")) {
			return true, false
		}
	}
	return headMediaOK, false
}

func isBBBURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return bbbPlaybackRe.MatchString(u.Path) || bbbDirectRe.MatchString(u.Path)
}

// resolveBBBDirect возвращает прямую ссылку на MP4 для ссылки воспроизведения
// BigBlueButton, признак её наличия и поддерживает ли сервер Range-запросы.
func resolveBBBDirect(raw string) (direct string, ok bool, rangeOK bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false, false
	}
	m := bbbPlaybackRe.FindStringSubmatch(u.Path)
	if m == nil {
		return "", false, false
	}
	directURL := url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/bbb-dl/" + m[1] + ".mp4"}
	direct = directURL.String()
	ok, rangeOK = urlMediaInfo(direct)
	if !ok {
		return "", false, false
	}
	return direct, true, rangeOK
}

// ---------- внешние программы ----------

func findTool(name string) (string, error) {
	names := []string{name}
	if runtime.GOOS == "windows" {
		names = []string{name + ".exe", name}
	}
	for _, n := range names {
		for _, dir := range []string{baseDir, filepath.Join(baseDir, "bin")} {
			candidate := filepath.Join(dir, n)
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				return candidate, nil
			}
		}
	}
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			if abs, aerr := filepath.Abs(p); aerr == nil {
				return abs, nil
			}
			return p, nil
		}
	}
	hint := name
	if runtime.GOOS == "windows" {
		hint = name + ".exe"
	}
	return "", clipErrorf("Не найдена программа %s. Убедитесь, что ffmpeg, ffprobe и yt-dlp лежат рядом с video-cut.", hint)
}

// lineWriter режет вывод дочернего процесса на строки по \r и \n.
type lineWriter struct {
	buf []byte
	fn  func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == '\r' || b == '\n' {
			if len(w.buf) > 0 {
				w.fn(string(w.buf))
				w.buf = w.buf[:0]
			}
			continue
		}
		if len(w.buf) < 8192 {
			w.buf = append(w.buf, b)
		}
	}
	return len(p), nil
}

func (w *lineWriter) Flush() {
	if len(w.buf) > 0 {
		w.fn(string(w.buf))
		w.buf = w.buf[:0]
	}
}

var (
	ffmpegTimeRe   = regexp.MustCompile(`(?:^|\s)time=(\d+):(\d+):(\d+(?:\.\d+)?)`)
	ytdlpPercentRe = regexp.MustCompile(`\[download\]\s+(\d+(?:\.\d+)?)%`)
)

func ffmpegProgress(line string, duration float64) (int, bool) {
	m := ffmpegTimeRe.FindStringSubmatch(line)
	if m == nil {
		return 0, false
	}
	if duration <= 0 {
		return -1, true
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	s, _ := strconv.ParseFloat(m[3], 64)
	pct := int(math.Round((float64(h*3600+mi*60) + s) / duration * 100))
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return pct, true
}

func ytdlpProgress(line string) (int, bool) {
	m := ytdlpPercentRe.FindStringSubmatch(line)
	if m == nil {
		return 0, false
	}
	v, _ := strconv.ParseFloat(m[1], 64)
	pct := int(math.Round(v))
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return pct, true
}

func runCmd(ctx context.Context, path string, args []string, stage string, rep reporter, progress func(string) (int, bool)) error {
	cmd := exec.CommandContext(ctx, path, args...)
	if rep.DirectOutput() {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		err := cmd.Run()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	handle := func(raw string) {
		line := strings.TrimSpace(raw)
		if line == "" {
			return
		}
		if progress != nil {
			if pct, ok := progress(line); ok {
				rep.Progress(pct)
				return
			}
		}
		rep.CommandLine(stage, line)
	}

	var wg sync.WaitGroup
	read := func(r io.Reader) {
		defer wg.Done()
		lw := &lineWriter{fn: handle}
		_, _ = io.Copy(lw, r)
		lw.Flush()
	}
	wg.Add(2)
	go read(stdout)
	go read(stderr)

	err = cmd.Wait()
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// ---------- скачивание, анализ, обрезка ----------

type runOptions struct {
	sourceRaw          string
	startRaw           string
	endRaw             string
	outputPath         string
	outDir             string
	stream             bool
	fast               bool
	force              bool
	profile            string
	maxHeight          int
	maxHeightSet       bool
	crf                int
	crfSet             bool
	preset             string
	presetSet          bool
	audioBitrate       string
	audioBitrateSet    bool
	cookies            string
	cookiesFromBrowser string
	ytDlpArgs          []string
}

func downloadSource(ctx context.Context, rawURL, workdir, ytdlp, ffmpeg string, ro *runOptions, rep reporter) (string, error) {
	resultFile := filepath.Join(workdir, "ytdlp_result.txt")
	outTmpl := filepath.Join(workdir, "%(title).150B [%(id)s].%(ext)s")
	args := []string{
		"--no-playlist",
		"--newline",
		"-f", "bv*[ext=mp4]+ba[ext=m4a]/b[ext=mp4]/bv*+ba/b",
		"--merge-output-format", "mp4/mkv",
		"--ffmpeg-location", filepath.Dir(ffmpeg),
		"-o", outTmpl,
		"--print-to-file", "after_move:filepath", resultFile,
	}
	if ro.cookies != "" {
		args = append(args, "--cookies", ro.cookies)
	}
	if ro.cookiesFromBrowser != "" {
		args = append(args, "--cookies-from-browser", ro.cookiesFromBrowser)
	}
	args = append(args, ro.ytDlpArgs...)
	args = append(args, "--", rawURL)

	rep.Stage("Скачивание записи по ссылке...")
	rep.Progress(-1)
	rep.Info("Скачивание записи по ссылке...")
	if err := runCmd(ctx, ytdlp, args, "download", rep, ytdlpProgress); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", clipErrorf("Не удалось скачать запись (yt-dlp завершился с ошибкой). Проверьте ссылку; если ресурс требует входа, попробуйте --cookies-from-browser firefox (или chrome и т.п.) либо --cookies path/to/cookies.txt.")
	}

	if data, err := os.ReadFile(resultFile); err == nil {
		lines := strings.Split(string(data), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			if line == "" {
				continue
			}
			p := line
			if !filepath.IsAbs(p) {
				p = filepath.Join(workdir, p)
			}
			if st, serr := os.Stat(p); serr == nil && !st.IsDir() {
				if abs, aerr := filepath.Abs(p); aerr == nil {
					return abs, nil
				}
				return p, nil
			}
		}
	}

	entries, err := os.ReadDir(workdir)
	if err != nil {
		return "", clipErrorf("Не удалось прочитать временную папку: %v", err)
	}
	var best string
	var bestSize int64 = -1
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || name == "ytdlp_result.txt" {
			continue
		}
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, ".part") || strings.HasSuffix(lower, ".ytdl") || strings.HasSuffix(lower, ".temp") {
			continue
		}
		info, ierr := entry.Info()
		if ierr != nil || info.Size() <= 0 {
			continue
		}
		if info.Size() > bestSize {
			best = filepath.Join(workdir, name)
			bestSize = info.Size()
		}
	}
	if best == "" {
		return "", clipErrorf("yt-dlp не сообщил путь к скачанному файлу.")
	}
	if abs, aerr := filepath.Abs(best); aerr == nil {
		return abs, nil
	}
	return best, nil
}

type probeResult struct {
	duration    float64
	hasDuration bool
	hasVideo    bool
	hasAudio    bool
	height      int
}

func probeMedia(ffprobe, source string) (probeResult, error) {
	cmd := exec.Command(ffprobe, "-v", "error", "-print_format", "json", "-show_format", "-show_streams", source)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return probeResult{}, clipErrorf("ffprobe не смог прочитать файл: %s", detail)
	}
	var data struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			CodecType string `json:"codec_type"`
			Height    int    `json:"height"`
			Duration  string `json:"duration"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &data); err != nil {
		return probeResult{}, clipErrorf("ffprobe вернул некорректный ответ.")
	}
	res := probeResult{}
	for _, stream := range data.Streams {
		if stream.CodecType == "video" && !res.hasVideo {
			res.hasVideo = true
			res.height = stream.Height
		}
		if stream.CodecType == "audio" {
			res.hasAudio = true
		}
	}
	if v, err := strconv.ParseFloat(strings.TrimSpace(data.Format.Duration), 64); err == nil && v > 0 {
		res.duration = v
		res.hasDuration = true
	}
	if !res.hasDuration {
		maxD := 0.0
		for _, stream := range data.Streams {
			if v, err := strconv.ParseFloat(strings.TrimSpace(stream.Duration), 64); err == nil && v > maxD {
				maxD = v
			}
		}
		if maxD > 0 {
			res.duration = maxD
			res.hasDuration = true
		}
	}
	return res, nil
}

type encodeConfig struct {
	fast         bool
	crf          int
	preset       string
	audioBitrate string
	maxHeight    int
}

func trimMedia(ctx context.Context, ffmpeg, source string, isRemote bool, output string, start, duration float64, sourceHeight int, cfg encodeConfig, rep reporter) error {
	var codecArgs []string
	if cfg.fast {
		rep.Stage("Быстрая обрезка без перекодирования...")
		rep.Info("Обрезка без перекодирования (--fast): старт привязан к ключевому кадру, длительность может отличаться на доли секунды.")
		codecArgs = []string{"-c", "copy"}
	} else {
		details := []string{fmt.Sprintf("H.264 CRF %d", cfg.crf), "preset " + cfg.preset}
		var scaleArgs []string
		if cfg.maxHeight > 0 && (sourceHeight == 0 || sourceHeight > cfg.maxHeight) {
			details = append(details, fmt.Sprintf("до %dp", cfg.maxHeight))
			scaleArgs = []string{"-vf", fmt.Sprintf("scale=-2:%d:flags=bicubic", cfg.maxHeight)}
		}
		details = append(details, "звук "+cfg.audioBitrate)
		rep.Stage("Обрезка и сжатие видео...")
		rep.Info("Точная обрезка (%s)...", strings.Join(details, ", "))
		codecArgs = []string{
			"-c:v", "libx264",
			"-preset", cfg.preset,
			"-crf", strconv.Itoa(cfg.crf),
			"-pix_fmt", "yuv420p",
		}
		codecArgs = append(codecArgs, scaleArgs...)
		codecArgs = append(codecArgs, "-c:a", "aac", "-b:a", cfg.audioBitrate)
	}
	rep.Progress(-1)

	args := []string{"-hide_banner", "-loglevel", "warning", "-stats"}
	if isRemote {
		args = append(args, "-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_delay_max", "5")
	}
	args = append(args,
		"-ss", fmt.Sprintf("%.3f", start),
		"-i", source,
		"-t", fmt.Sprintf("%.3f", duration),
		"-map", "0:v:0",
		"-map", "0:a:0?",
	)
	args = append(args, codecArgs...)
	args = append(args, "-movflags", "+faststart", "-f", "mp4", "-y", output)

	_, statErr := os.Stat(output)
	existedBefore := statErr == nil

	progressFn := func(line string) (int, bool) {
		return ffmpegProgress(line, duration)
	}
	if err := runCmd(ctx, ffmpeg, args, "encode", rep, progressFn); err != nil {
		if !existedBefore {
			os.Remove(output)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return clipErrorf("ffmpeg не смог обрезать видео (см. сообщения выше).")
	}
	st, err := os.Stat(output)
	if err != nil || st.Size() == 0 {
		if !existedBefore {
			os.Remove(output)
		}
		return clipErrorf("ffmpeg завершился, но итоговый файл не создан.")
	}
	return nil
}

func buildDefaultOutput(stemSource string, stemIsLocal bool, outDir string, start, end float64) (string, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", clipErrorf("Не удалось создать папку %s: %v", outDir, err)
	}
	stem := sourceStem(stemSource, stemIsLocal)
	base := fmt.Sprintf("%s_%s-%s", stem, formatForFilename(start), formatForFilename(end))
	candidate := filepath.Join(outDir, base+".mp4")
	for counter := 2; ; counter++ {
		_, err := os.Stat(candidate)
		if err != nil {
			if os.IsNotExist(err) {
				return candidate, nil
			}
			return "", clipErrorf("Не удалось проверить файл %s: %v", candidate, err)
		}
		candidate = filepath.Join(outDir, fmt.Sprintf("%s_%d.mp4", base, counter))
	}
}

func runPipeline(ctx context.Context, ro *runOptions, rep reporter) (*runResult, error) {
	start, err := parseTime(ro.startRaw)
	if err != nil {
		return nil, err
	}
	end, err := parseTime(ro.endRaw)
	if err != nil {
		return nil, err
	}
	if end <= start {
		return nil, clipErrorf("Конец интервала (%s) должен быть больше начала (%s).", ro.endRaw, ro.startRaw)
	}

	effectiveProfile := ro.profile
	if effectiveProfile == "auto" {
		if isBBBURL(ro.sourceRaw) {
			effectiveProfile = "compact"
		} else {
			effectiveProfile = "standard"
		}
	}
	defaults := standardDefaults
	if effectiveProfile == "compact" {
		defaults = compactDefaults
	}
	crf := defaults.crf
	if ro.crfSet {
		crf = ro.crf
	}
	preset := defaults.preset
	if ro.presetSet {
		preset = ro.preset
	}
	audioBitrate := defaults.audioBitrate
	if ro.audioBitrateSet {
		audioBitrate = ro.audioBitrate
	}
	maxHeight := defaults.maxHeight
	if ro.maxHeightSet {
		maxHeight = ro.maxHeight
	}

	if crf < 0 || crf > 51 {
		return nil, clipErrorf("--crf должен быть в диапазоне 0..51.")
	}
	if maxHeight < 0 || (maxHeight != 0 && (maxHeight < 144 || maxHeight%2 != 0)) {
		return nil, clipErrorf("--max-height должен быть 0 (без масштабирования) или чётным числом не меньше 144.")
	}
	if ro.fast && maxHeight > 0 {
		return nil, clipErrorf("--fast нельзя сочетать с уменьшением разрешения (--profile compact или --max-height > 0): без перекодирования масштабирование невозможно. Используйте --profile standard --fast либо уберите --fast.")
	}
	if !validPresets[preset] {
		return nil, clipErrorf("Неизвестный preset x264: %s.", preset)
	}

	ffmpegPath, err := findTool("ffmpeg")
	if err != nil {
		return nil, err
	}
	ffprobePath, err := findTool("ffprobe")
	if err != nil {
		return nil, err
	}

	if effectiveProfile == "compact" {
		parts := []string{}
		if maxHeight > 0 {
			parts = append(parts, fmt.Sprintf("высота до %dp", maxHeight))
		}
		parts = append(parts, fmt.Sprintf("H.264 CRF %d", crf), "preset "+preset, "звук "+audioBitrate)
		rep.Info("Профиль: компактный (%s).", strings.Join(parts, ", "))
	}

	localPath, isLocal, err := resolveLocalSource(ro.sourceRaw)
	if err != nil {
		return nil, err
	}

	var source string
	var isRemote bool
	var stemSource string
	var stemIsLocal bool
	var tmpDir string
	defer func() {
		if tmpDir != "" {
			os.RemoveAll(tmpDir)
		}
	}()

	bbbDirect := ""
	bbbRangeOK := false
	if !isLocal {
		bbbDirect, _, bbbRangeOK = resolveBBBDirect(ro.sourceRaw)
	}

	if isLocal {
		source = localPath
		stemSource = localPath
		stemIsLocal = true
		rep.Info("Исходный файл: %s", source)
	} else if bbbDirect != "" && bbbRangeOK {
		source = bbbDirect
		isRemote = true
		stemSource = bbbDirect
		stemIsLocal = false
		rep.Info("BigBlueButton: найдена прямая MP4-ссылка, читаю только нужный фрагмент по HTTP (без скачивания всей записи).")
	} else if ro.stream {
		u, uerr := url.Parse(ro.sourceRaw)
		if uerr != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, clipErrorf("--stream работает только с http(s)-ссылками.")
		}
		source = ro.sourceRaw
		isRemote = true
		stemSource = source
		stemIsLocal = false
		rep.Info("Потоковое чтение по URL через ffmpeg (без полной загрузки)...")
	} else {
		ytdlpPath, terr := findTool("yt-dlp")
		if terr != nil {
			return nil, terr
		}
		tmpDir, err = os.MkdirTemp("", "video-cut-*")
		if err != nil {
			return nil, clipErrorf("Не удалось создать временную папку: %v", err)
		}
		downloadURL := ro.sourceRaw
		if bbbDirect != "" {
			// Прямая MP4-ссылка есть, но сервер не поддерживает Range —
			// скачиваем файл целиком через yt-dlp, а потом обрезаем локально.
			downloadURL = bbbDirect
			stemSource = bbbDirect
			stemIsLocal = false
			rep.Info("BigBlueButton: найдена прямая MP4-ссылка; сервер не поддерживает Range, скачиваю файл целиком через yt-dlp...")
		}
		downloaded, derr := downloadSource(ctx, downloadURL, tmpDir, ytdlpPath, ffmpegPath, ro, rep)
		if derr != nil {
			return nil, derr
		}
		source = downloaded
		if bbbDirect == "" {
			stemSource = downloaded
			stemIsLocal = true
		}
		rep.Info("Скачано: %s", filepath.Base(downloaded))
	}

	rep.Stage("Анализ видео...")
	rep.Progress(-1)
	info, err := probeMedia(ffprobePath, source)
	if err != nil {
		return nil, err
	}
	if !info.hasVideo {
		return nil, clipErrorf("В источнике нет видеодорожки.")
	}
	durText := "неизвестна"
	if info.hasDuration {
		durText = formatHMS(info.duration)
	}
	if !info.hasAudio {
		durText += " (без звука)"
	}
	rep.Info("Длительность источника: %s", durText)

	if info.hasDuration {
		if start >= info.duration {
			return nil, clipErrorf("Начало %s за пределами записи (длительность %s).", ro.startRaw, formatHMS(info.duration))
		}
		if end > info.duration {
			if end-info.duration > 0.05 {
				rep.Warn("Внимание: конец %s больше длительности записи; обрезка до %s.", formatHMS(end), formatHMS(info.duration))
			}
			end = info.duration
		}
	}
	clipDuration := end - start
	if clipDuration < 0.05 {
		return nil, clipErrorf("Получился слишком короткий фрагмент (меньше 0.05 с).")
	}

	var output string
	if ro.outputPath != "" {
		outRaw := expandUserPath(ro.outputPath)
		if filepath.Ext(outRaw) == "" {
			outRaw += ".mp4"
		}
		abs, aerr := filepath.Abs(outRaw)
		if aerr != nil {
			abs = outRaw
		}
		output = abs
		if isLocal && samePath(output, localPath) {
			return nil, clipErrorf("Итоговый файл совпадает с исходным — это перезапишет источник.")
		}
		if _, serr := os.Stat(output); serr == nil && !ro.force {
			return nil, clipErrorf("Файл уже существует: %s. Укажите другое имя или добавьте --force.", output)
		}
		if merr := os.MkdirAll(filepath.Dir(output), 0o755); merr != nil {
			return nil, clipErrorf("Не удалось создать папку %s: %v", filepath.Dir(output), merr)
		}
	} else {
		outDirRaw := expandUserPath(ro.outDir)
		if outDirRaw == "" {
			outDirRaw = "."
		}
		outDir, aerr := filepath.Abs(outDirRaw)
		if aerr != nil {
			outDir = outDirRaw
		}
		output, err = buildDefaultOutput(stemSource, stemIsLocal, outDir, start, end)
		if err != nil {
			return nil, err
		}
	}

	rep.Info("Вырезаю интервал %s – %s (%.2f с) → %s", formatHMS(start), formatHMS(end), clipDuration, output)
	cfg := encodeConfig{fast: ro.fast, crf: crf, preset: preset, audioBitrate: audioBitrate, maxHeight: maxHeight}
	if err := trimMedia(ctx, ffmpegPath, source, isRemote, output, start, clipDuration, info.height, cfg, rep); err != nil {
		return nil, err
	}

	rep.Stage("Проверка результата...")
	rep.Progress(-1)
	res := &runResult{Output: output}
	durSuffix := ""
	if result, perr := probeMedia(ffprobePath, output); perr == nil && result.hasDuration {
		res.Duration = result.duration
		res.HasDuration = true
		durSuffix = ", " + formatHMS(result.duration)
	}
	sizeSuffix := ""
	if st, serr := os.Stat(output); serr == nil {
		res.Size = st.Size()
		sizeSuffix = humanSize(st.Size())
	}
	if sizeSuffix != "" {
		rep.Info("Готово: %s (%s%s)", output, sizeSuffix, durSuffix)
	} else {
		rep.Info("Готово: %s%s", output, durSuffix)
	}
	return res, nil
}

// ---------- командная строка ----------

type cliOptions struct {
	positional         []string
	outputFlag         string
	outDir             string
	stream             bool
	fast               bool
	force              bool
	help               bool
	version            bool
	profile            string
	maxHeight          int
	maxHeightSet       bool
	crf                int
	crfSet             bool
	preset             string
	presetSet          bool
	audioBitrate       string
	audioBitrateSet    bool
	cookies            string
	cookiesFromBrowser string
	ytDlpArgs          []string
}

func parseCLI(args []string) (*cliOptions, error) {
	o := &cliOptions{outDir: ".", profile: "compact"}
	endOpts := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endOpts && a == "--" {
			endOpts = true
			continue
		}
		if !endOpts && strings.HasPrefix(a, "--") {
			name, val, hasVal := strings.Cut(a, "=")
			getVal := func() (string, error) {
				if hasVal {
					return val, nil
				}
				i++
				if i >= len(args) {
					return "", clipErrorf("Опция %s требует значение.", name)
				}
				return args[i], nil
			}
			noVal := func() error {
				if hasVal {
					return clipErrorf("Опция %s не принимает значение.", name)
				}
				return nil
			}
			parseIntVal := func() (int, error) {
				s, err := getVal()
				if err != nil {
					return 0, err
				}
				n, cerr := strconv.Atoi(strings.TrimSpace(s))
				if cerr != nil {
					return 0, clipErrorf("Опция %s ожидает целое число, получено %q.", name, s)
				}
				return n, nil
			}

			switch name {
			case "--output":
				v, err := getVal()
				if err != nil {
					return nil, err
				}
				o.outputFlag = v
			case "--out-dir":
				v, err := getVal()
				if err != nil {
					return nil, err
				}
				o.outDir = v
			case "--stream":
				if err := noVal(); err != nil {
					return nil, err
				}
				o.stream = true
			case "--fast":
				if err := noVal(); err != nil {
					return nil, err
				}
				o.fast = true
			case "--force":
				if err := noVal(); err != nil {
					return nil, err
				}
				o.force = true
			case "--help":
				o.help = true
			case "--version":
				o.version = true
			case "--profile":
				v, err := getVal()
				if err != nil {
					return nil, err
				}
				v = strings.ToLower(strings.TrimSpace(v))
				if v != "auto" && v != "compact" && v != "standard" {
					return nil, clipErrorf("Неизвестный профиль %q. Доступно: auto, compact, standard.", v)
				}
				o.profile = v
			case "--max-height":
				n, err := parseIntVal()
				if err != nil {
					return nil, err
				}
				o.maxHeight = n
				o.maxHeightSet = true
			case "--crf":
				n, err := parseIntVal()
				if err != nil {
					return nil, err
				}
				o.crf = n
				o.crfSet = true
			case "--preset":
				v, err := getVal()
				if err != nil {
					return nil, err
				}
				o.preset = v
				o.presetSet = true
			case "--audio-bitrate":
				v, err := getVal()
				if err != nil {
					return nil, err
				}
				o.audioBitrate = v
				o.audioBitrateSet = true
			case "--cookies":
				v, err := getVal()
				if err != nil {
					return nil, err
				}
				o.cookies = v
			case "--cookies-from-browser":
				v, err := getVal()
				if err != nil {
					return nil, err
				}
				o.cookiesFromBrowser = v
			case "--yt-dlp-arg":
				v, err := getVal()
				if err != nil {
					return nil, err
				}
				o.ytDlpArgs = append(o.ytDlpArgs, v)
			default:
				return nil, clipErrorf("Неизвестная опция: %s", name)
			}
			continue
		}
		if !endOpts && strings.HasPrefix(a, "-") && a != "-" {
			switch {
			case a == "-o":
				i++
				if i >= len(args) {
					return nil, clipErrorf("Опция -o требует значение.")
				}
				o.outputFlag = args[i]
			case strings.HasPrefix(a, "-o") && len(a) > 2:
				o.outputFlag = a[2:]
			case a == "-h":
				o.help = true
			default:
				return nil, clipErrorf("Неизвестная опция: %s", a)
			}
			continue
		}
		o.positional = append(o.positional, a)
	}
	return o, nil
}

const helpText = `video-cut — обрезка и сжатие видео в MP4

Использование:
  video-cut.exe URL START END [OUTPUT] [опции]
  video-cut.exe URL START END -o OUTPUT [опции]
  video-cut.exe                     интерактивный режим (подсказки по шагам)
  video-cut.exe ВИДЕОФАЙЛ           интерактивный режим с готовым источником

Аргументы:
  URL       ссылка на запись или путь к локальному видеофайлу
  START     начало фрагмента: SS, MM:SS, HH:MM:SS или 1h2m3s
  END       конец фрагмента (не включается), тот же формат
  OUTPUT    путь к итоговому MP4 (или используйте -o OUTPUT)

Профили сжатия:
  compact   (по умолчанию) до 480p, H.264 CRF 28, preset veryfast, AAC 96k
  standard  исходное разрешение, H.264 CRF 20, preset medium, AAC 192k
  auto      compact для записей BigBlueButton, иначе standard

Опции:
  -o, --output FILE             путь к итоговому MP4
  --out-dir DIR                 папка для файла, если не задан OUTPUT/-o
  --profile auto|compact|standard
  --max-height N                ограничить высоту (compact: 480, standard: 0)
  --crf N                       качество x264, 0–51, меньше = лучше
  --preset NAME                 скорость/сжатие x264 (medium, veryfast, ...)
  --audio-bitrate RATE          битрейт AAC (96k, 192k, ...)
  --stream                      читать прямой http(s)-медиафайл без полной загрузки
  --fast                        обрезка без перекодирования (без масштабирования)
  --cookies FILE                cookies.txt для yt-dlp
  --cookies-from-browser NAME   cookies из браузера (firefox, chrome, edge, ...)
  --yt-dlp-arg ARG              дополнительный аргумент yt-dlp (можно повторять)
  --force                       перезаписать существующий OUTPUT
  -h, --help                    эта справка
  --version                     версия программы

Ссылки BigBlueButton (/playback/presentation/2.3/...) распознаются автоматически:
находится прямая MP4-ссылка /bbb-dl/...mp4, и читается только нужный фрагмент.

Примеры:
  video-cut.exe "https://example.com/record" 01:26:40 01:39:30 "%USERPROFILE%\Videos\clip.mp4"
  video-cut.exe "https://example.com/record" 01:26:40 01:39:30 clip.mp4 --max-height 720
  video-cut.exe "%USERPROFILE%\Videos\video.mp4" 10 25 clip.mp4
`

// ---------- интерактивный режим ----------

func askLine(reader *bufio.Reader, prompt string) (string, error) {
	fmt.Print(prompt)
	line, err := reader.ReadString('\n')
	if err != nil {
		if err == io.EOF && len(line) > 0 {
			return strings.TrimSpace(line), nil
		}
		if err == io.EOF {
			return "", clipErrorf("Ввод завершён.")
		}
		return "", clipErrorf("Ошибка чтения ввода: %v", err)
	}
	return strings.TrimSpace(line), nil
}

func askSource(reader *bufio.Reader, prefill string) (string, error) {
	if prefill != "" {
		src := strings.TrimSpace(strings.Trim(prefill, "\"'"))
		fmt.Printf("Ссылка или файл: %s\n", src)
		return src, nil
	}
	for {
		line, err := askLine(reader, "Ссылка на запись или путь к видеофайлу: ")
		if err != nil {
			return "", err
		}
		src := strings.TrimSpace(strings.Trim(line, "\"'"))
		if src != "" {
			return src, nil
		}
		fmt.Println("Введите ссылку или путь к файлу.")
	}
}

func askTime(reader *bufio.Reader, prompt string) (float64, error) {
	for {
		line, err := askLine(reader, prompt)
		if err != nil {
			return 0, err
		}
		value, perr := parseTime(line)
		if perr != nil {
			fmt.Println("Ошибка:", perr)
			continue
		}
		return value, nil
	}
}

func askStart(reader *bufio.Reader) (float64, error) {
	return askTime(reader, "Начало фрагмента (например, 00:05:10): ")
}

func askEnd(reader *bufio.Reader, start float64) (float64, error) {
	for {
		value, err := askTime(reader, "Конец фрагмента (например, 00:06:00): ")
		if err != nil {
			return 0, err
		}
		if value <= start {
			fmt.Println("Конец должен быть больше начала. Попробуйте снова.")
			continue
		}
		return value, nil
	}
}

func defaultInteractiveOutput(source string, start, end float64) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", clipErrorf("Не удалось определить папку пользователя.")
	}
	videos := filepath.Join(home, "Videos")
	if err := os.MkdirAll(videos, 0o755); err != nil {
		return "", clipErrorf("Не удалось создать папку %s: %v", videos, err)
	}
	stem := "video"
	if localPath, isLocal, lerr := resolveLocalSource(source); lerr == nil && isLocal {
		base := filepath.Base(localPath)
		stem = strings.TrimSuffix(base, filepath.Ext(base))
	} else if isBBBURL(source) {
		stem = "recording"
	} else if u, uerr := url.Parse(source); uerr == nil {
		last := urlpath.Base(strings.TrimRight(u.Path, "/"))
		last = strings.TrimSuffix(last, urlpath.Ext(last))
		if last != "" && last != "." && last != "/" {
			stem = last
		}
	}
	stem = sanitizeFilename(strings.TrimSpace(stripIDRe.ReplaceAllString(stem, "")), 80)
	base := fmt.Sprintf("%s_%s-%s", stem, formatForFilename(start), formatForFilename(end))
	candidate := filepath.Join(videos, base+".mp4")
	for counter := 2; ; counter++ {
		_, serr := os.Stat(candidate)
		if serr != nil {
			if os.IsNotExist(serr) {
				return candidate, nil
			}
			return "", clipErrorf("Не удалось проверить файл %s: %v", candidate, serr)
		}
		candidate = filepath.Join(videos, fmt.Sprintf("%s_%d.mp4", base, counter))
	}
}

func askOutput(reader *bufio.Reader, defaultOut, defaultDir string) (string, bool, error) {
	for {
		line, err := askLine(reader, fmt.Sprintf("Куда сохранить [%s]: ", defaultOut))
		if err != nil {
			return "", false, err
		}
		out := defaultOut
		if line != "" {
			p := expandUserPath(line)
			if filepath.Ext(p) == "" {
				p += ".mp4"
			}
			if !filepath.IsAbs(p) {
				p = filepath.Join(defaultDir, p)
			}
			if abs, aerr := filepath.Abs(p); aerr == nil {
				out = abs
			} else {
				out = p
			}
		}
		if _, serr := os.Stat(out); serr == nil {
			ans, aerr := askLine(reader, "Файл уже существует. Перезаписать? [y/N]: ")
			if aerr != nil {
				return "", false, aerr
			}
			ans = strings.ToLower(strings.TrimSpace(ans))
			if ans == "y" || ans == "yes" || ans == "д" || ans == "да" {
				return out, true, nil
			}
			continue
		}
		return out, false, nil
	}
}

func runInteractive(reader *bufio.Reader, prefill string) (*runOptions, error) {
	fmt.Println("=== video-cut: обрезка и сжатие видео ===")
	fmt.Println("По умолчанию результат сжимается до 480p (H.264 CRF 28, AAC 96k).")
	fmt.Println()

	source, err := askSource(reader, prefill)
	if err != nil {
		return nil, err
	}
	start, err := askStart(reader)
	if err != nil {
		return nil, err
	}
	end, err := askEnd(reader, start)
	if err != nil {
		return nil, err
	}
	defaultOut, err := defaultInteractiveOutput(source, start, end)
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	videosDir := filepath.Join(home, "Videos")
	output, force, err := askOutput(reader, defaultOut, videosDir)
	if err != nil {
		return nil, err
	}
	fmt.Println()
	return &runOptions{
		sourceRaw:  source,
		startRaw:   strconv.FormatFloat(start, 'f', 3, 64),
		endRaw:     strconv.FormatFloat(end, 'f', 3, 64),
		outputPath: output,
		force:      force,
		outDir:     ".",
		profile:    "compact",
	}, nil
}

func printErr(err error) {
	fmt.Fprintln(os.Stderr, "Ошибка: "+err.Error())
}

func realMain() int {
	args := os.Args[1:]

	// Двойной клик (нет аргументов) или перетаскивание одного файла/ссылки
	// на video-cut.exe — запускаем пошаговый интерактивный режим.
	if len(args) == 0 || (len(args) == 1 && !strings.HasPrefix(args[0], "-")) {
		reader := bufio.NewReader(os.Stdin)
		prefill := ""
		if len(args) == 1 {
			prefill = args[0]
		}
		code := 0
		ro, err := runInteractive(reader, prefill)
		if err != nil {
			printErr(err)
			code = 1
		} else if _, err := runPipeline(context.Background(), ro, cliReporter{}); err != nil {
			printErr(err)
			code = 1
		}
		fmt.Print("\nНажмите Enter, чтобы закрыть окно...")
		reader.ReadString('\n')
		return code
	}

	cli, err := parseCLI(args)
	if err != nil {
		printErr(err)
		fmt.Println("Подсказка: video-cut.exe --help")
		return 1
	}
	if cli.help {
		_, _ = os.Stdout.WriteString(helpText)
		return 0
	}
	if cli.version {
		fmt.Println("video-cut " + version)
		return 0
	}
	if len(cli.positional) < 3 {
		printErr(clipErrorf("нужно указать ссылку (или файл), начало и конец. Подсказка: video-cut.exe --help"))
		return 1
	}
	if len(cli.positional) > 4 {
		printErr(clipErrorf("слишком много аргументов. Подсказка: video-cut.exe --help"))
		return 1
	}
	if cli.outputFlag != "" && len(cli.positional) == 4 {
		printErr(clipErrorf("Путь к итоговому файлу указан дважды. Используйте либо -o FILE, либо последний аргумент OUTPUT, но не оба одновременно."))
		return 1
	}

	ro := &runOptions{
		sourceRaw:          cli.positional[0],
		startRaw:           cli.positional[1],
		endRaw:             cli.positional[2],
		outDir:             cli.outDir,
		stream:             cli.stream,
		fast:               cli.fast,
		force:              cli.force,
		profile:            cli.profile,
		maxHeight:          cli.maxHeight,
		maxHeightSet:       cli.maxHeightSet,
		crf:                cli.crf,
		crfSet:             cli.crfSet,
		preset:             cli.preset,
		presetSet:          cli.presetSet,
		audioBitrate:       cli.audioBitrate,
		audioBitrateSet:    cli.audioBitrateSet,
		cookies:            cli.cookies,
		cookiesFromBrowser: cli.cookiesFromBrowser,
		ytDlpArgs:          cli.ytDlpArgs,
	}
	if cli.outputFlag != "" {
		ro.outputPath = cli.outputFlag
	} else if len(cli.positional) == 4 {
		ro.outputPath = cli.positional[3]
	}

	if _, err := runPipeline(context.Background(), ro, cliReporter{}); err != nil {
		printErr(err)
		return 1
	}
	return 0
}
