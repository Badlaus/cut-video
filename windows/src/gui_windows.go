//go:build windows && !cli

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

type guiApp struct {
	mw              *walk.MainWindow
	sourceEdit      *walk.LineEdit
	startEdit       *walk.LineEdit
	endEdit         *walk.LineEdit
	outputEdit      *walk.LineEdit
	profileCombo    *walk.ComboBox
	logEdit         *walk.TextEdit
	progressBar     *walk.ProgressBar
	statusLabel     *walk.Label
	browseSourceBtn *walk.PushButton
	browseOutputBtn *walk.PushButton
	runButton       *walk.PushButton
	cancelButton    *walk.PushButton
	openButton      *walk.PushButton

	mu               sync.Mutex
	running          bool
	closeAfterFinish bool
	cancel           context.CancelFunc
	lastOutput       string
	autoOutput       bool
	settingOutput    bool
	stage            string
}

type guiReporter struct {
	app *guiApp
}

func (g *guiReporter) sync(fn func()) {
	g.app.mu.Lock()
	defer g.app.mu.Unlock()
	if g.app.mw != nil {
		g.app.mw.Synchronize(fn)
	}
}

func (g *guiReporter) Info(format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	g.sync(func() { g.app.appendLog(text) })
}

func (g *guiReporter) Warn(format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	g.sync(func() { g.app.appendLog(text) })
}

func (g *guiReporter) Stage(text string) {
	g.sync(func() {
		g.app.stage = text
		_ = g.app.statusLabel.SetText(text)
		g.app.setProgress(-1)
	})
}

func (g *guiReporter) Progress(percent int) {
	g.sync(func() {
		if percent >= 0 {
			if g.app.stage != "" {
				stageName := strings.TrimRight(g.app.stage, ".")
				_ = g.app.statusLabel.SetText(fmt.Sprintf("%s — %d%%", stageName, percent))
			}
			g.app.setProgress(percent)
		} else {
			g.app.setProgress(-1)
		}
	})
}

func (g *guiReporter) CommandLine(stage, line string) {
	g.sync(func() { g.app.appendLog(line) })
}

func (g *guiReporter) DirectOutput() bool { return false }

func (a *guiApp) appendLog(line string) {
	if a.logEdit == nil {
		return
	}
	if a.logEdit.TextLength() > 300000 {
		_ = a.logEdit.SetText("")
	}
	a.logEdit.AppendText(line + "\r\n")
}

func (a *guiApp) setProgress(percent int) {
	if a.progressBar == nil {
		return
	}
	if percent < 0 {
		a.progressBar.SetRange(0, 100)
		a.progressBar.SetValue(0)
		_ = a.progressBar.SetMarqueeMode(true)
		return
	}
	_ = a.progressBar.SetMarqueeMode(false)
	a.progressBar.SetRange(0, 100)
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	a.progressBar.SetValue(percent)
}

func (a *guiApp) showError(msg string) {
	walk.MsgBox(a.mw, "Cut Video", msg, walk.MsgBoxOK|walk.MsgBoxIconError)
}

func (a *guiApp) setInputsEnabled(enabled bool) {
	a.sourceEdit.SetEnabled(enabled)
	a.startEdit.SetEnabled(enabled)
	a.endEdit.SetEnabled(enabled)
	a.outputEdit.SetEnabled(enabled)
	a.profileCombo.SetEnabled(enabled)
	a.browseSourceBtn.SetEnabled(enabled)
	a.browseOutputBtn.SetEnabled(enabled)
}

func (a *guiApp) setOutputText(text string) {
	if a.outputEdit == nil {
		return
	}
	a.settingOutput = true
	_ = a.outputEdit.SetText(text)
	a.settingOutput = false
}

// updateDefaultOutput подставляет путь сохранения в папку «Видео»,
// пока пользователь не выбрал/не ввёл свой путь вручную.
func (a *guiApp) updateDefaultOutput() {
	if a.running || !a.autoOutput {
		return
	}
	source := strings.TrimSpace(a.sourceEdit.Text())
	if source == "" {
		return
	}
	start, err1 := parseTime(strings.TrimSpace(a.startEdit.Text()))
	end, err2 := parseTime(strings.TrimSpace(a.endEdit.Text()))
	if err1 != nil || err2 != nil || end <= start {
		return
	}
	def, err := defaultInteractiveOutput(source, start, end)
	if err == nil {
		a.setOutputText(def)
	}
}

func (a *guiApp) browseSource() {
	if a.running {
		return
	}
	dlg := new(walk.FileDialog)
	dlg.Title = "Выберите видеофайл"
	dlg.Filter = "Видеофайлы (*.mp4;*.mkv;*.webm;*.mov;*.avi;*.m4v)|*.mp4;*.mkv;*.webm;*.mov;*.avi;*.m4v|Все файлы (*.*)|*.*"
	dlg.FilterIndex = 1
	ok, err := dlg.ShowOpen(a.mw)
	if err != nil {
		a.showError("Не удалось открыть диалог выбора файла: " + err.Error())
		return
	}
	if !ok {
		return
	}
	_ = a.sourceEdit.SetText(dlg.FilePath)
	a.autoOutput = true
	a.updateDefaultOutput()
}

// showSaveDialog показывает системный диалог сохранения без OFN_FILEMUSTEXIST,
// чтобы можно было ввести имя нового файла.
func showSaveDialog(owner walk.Form, title, initialPath, filter string) (string, bool, error) {
	buf := make([]uint16, 2048)
	if initialPath != "" {
		encoded := utf16.Encode([]rune(initialPath))
		if len(encoded) < len(buf)-1 {
			copy(buf, encoded)
		}
	}

	filterText := strings.ReplaceAll(filter, "|", "\x00")
	filterUTF16 := utf16.Encode([]rune(filterText))
	filterUTF16 = append(filterUTF16, 0, 0)

	titlePtr, _ := syscall.UTF16PtrFromString(title)
	defExtPtr, _ := syscall.UTF16PtrFromString("mp4")

	ofn := &win.OPENFILENAME{
		LStructSize:  uint32(unsafe.Sizeof(win.OPENFILENAME{})),
		LpstrFilter:  &filterUTF16[0],
		NFilterIndex: 1,
		LpstrFile:    &buf[0],
		NMaxFile:     uint32(len(buf)),
		LpstrTitle:   titlePtr,
		LpstrDefExt:  defExtPtr,
		Flags: win.OFN_EXPLORER | win.OFN_OVERWRITEPROMPT | win.OFN_PATHMUSTEXIST |
			win.OFN_NOCHANGEDIR | win.OFN_HIDEREADONLY,
	}
	if owner != nil {
		ofn.HwndOwner = owner.Handle()
	}
	if !win.GetSaveFileName(ofn) {
		if errno := win.CommDlgExtendedError(); errno != 0 {
			return "", false, fmt.Errorf("код ошибки %d", errno)
		}
		return "", false, nil
	}
	return syscall.UTF16ToString(buf), true, nil
}

func (a *guiApp) browseOutput() {
	if a.running {
		return
	}
	initial := strings.TrimSpace(a.outputEdit.Text())
	if initial == "" {
		source := strings.TrimSpace(a.sourceEdit.Text())
		start, err1 := parseTime(strings.TrimSpace(a.startEdit.Text()))
		end, err2 := parseTime(strings.TrimSpace(a.endEdit.Text()))
		if source != "" && err1 == nil && err2 == nil && end > start {
			if def, err := defaultInteractiveOutput(source, start, end); err == nil {
				initial = def
			}
		}
	}
	if initial == "" {
		if home, err := os.UserHomeDir(); err == nil {
			videos := filepath.Join(home, "Videos")
			_ = os.MkdirAll(videos, 0o755)
			initial = filepath.Join(videos, "video.mp4")
		}
	}
	path, ok, err := showSaveDialog(a.mw, "Куда сохранить видео", initial, "MP4 видео (*.mp4)|*.mp4")
	if err != nil {
		a.showError("Не удалось открыть диалог сохранения: " + err.Error())
		return
	}
	if !ok {
		return
	}
	if filepath.Ext(path) == "" {
		path += ".mp4"
	}
	a.autoOutput = false
	a.setOutputText(path)
}

func (a *guiApp) openOutputFolder() {
	if a.lastOutput == "" {
		return
	}
	folder := filepath.Dir(a.lastOutput)
	if err := exec.Command("explorer.exe", folder).Start(); err != nil {
		a.showError("Не удалось открыть папку: " + err.Error())
	}
}

func (a *guiApp) onCancel() {
	if !a.running || a.cancel == nil {
		return
	}
	_ = a.statusLabel.SetText("Отмена операции...")
	a.cancelButton.SetEnabled(false)
	a.cancel()
}

func (a *guiApp) onRun() {
	if a.running {
		return
	}
	source := strings.TrimSpace(a.sourceEdit.Text())
	if source == "" {
		a.showError("Укажите ссылку на запись или путь к видеофайлу.")
		_ = a.sourceEdit.SetFocus()
		return
	}
	startRaw := strings.TrimSpace(a.startEdit.Text())
	endRaw := strings.TrimSpace(a.endEdit.Text())
	start, err := parseTime(startRaw)
	if err != nil {
		a.showError("Начало: " + err.Error())
		_ = a.startEdit.SetFocus()
		return
	}
	end, err := parseTime(endRaw)
	if err != nil {
		a.showError("Конец: " + err.Error())
		_ = a.endEdit.SetFocus()
		return
	}
	if end <= start {
		a.showError("Конец интервала должен быть больше начала.")
		_ = a.endEdit.SetFocus()
		return
	}

	output := strings.TrimSpace(a.outputEdit.Text())
	if output == "" {
		def, derr := defaultInteractiveOutput(source, start, end)
		if derr != nil {
			a.showError(derr.Error())
			return
		}
		output = def
	} else {
		output = expandUserPath(output)
		if filepath.Ext(output) == "" {
			output += ".mp4"
		}
		if !filepath.IsAbs(output) {
			if home, herr := os.UserHomeDir(); herr == nil {
				output = filepath.Join(home, "Videos", output)
			}
		}
		if abs, aerr := filepath.Abs(output); aerr == nil {
			output = abs
		}
	}
	a.setOutputText(output)

	overwrite := false
	if _, serr := os.Stat(output); serr == nil {
		ans := walk.MsgBox(
			a.mw,
			"Cut Video",
			fmt.Sprintf("Файл уже существует:\n%s\n\nПерезаписать?", output),
			walk.MsgBoxYesNo|walk.MsgBoxIconQuestion,
		)
		if ans != walk.DlgCmdYes {
			_ = a.outputEdit.SetFocus()
			return
		}
		overwrite = true
	}

	profile := "compact"
	maxHeight := 0
	maxHeightSet := false
	switch a.profileCombo.CurrentIndex() {
	case 1:
		maxHeight = 720
		maxHeightSet = true
	case 2:
		profile = "standard"
	}

	ro := &runOptions{
		sourceRaw:    source,
		startRaw:     startRaw,
		endRaw:       endRaw,
		outputPath:   output,
		outDir:       ".",
		profile:      profile,
		maxHeight:    maxHeight,
		maxHeightSet: maxHeightSet,
		force:        overwrite,
	}

	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.running = true
	a.closeAfterFinish = false
	a.lastOutput = ""
	a.openButton.SetEnabled(false)
	a.runButton.SetEnabled(false)
	a.cancelButton.SetEnabled(true)
	a.setInputsEnabled(false)
	a.setProgress(-1)
	a.stage = "Подготовка..."
	_ = a.statusLabel.SetText(a.stage)
	a.appendLog("")
	a.appendLog("────────────────────────────────────────")

	rep := &guiReporter{app: a}
	go func() {
		res, runErr := runPipeline(ctx, ro, rep)
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.mw != nil {
			a.mw.Synchronize(func() { a.finish(res, runErr) })
		}
	}()
}

func (a *guiApp) finish(res *runResult, err error) {
	a.running = false
	a.cancel = nil
	a.setInputsEnabled(true)
	a.runButton.SetEnabled(true)
	a.cancelButton.SetEnabled(false)

	if err != nil {
		_ = a.progressBar.SetMarqueeMode(false)
		if errors.Is(err, context.Canceled) {
			_ = a.statusLabel.SetText("Отменено")
			a.setProgress(0)
			a.appendLog("Операция отменена.")
		} else {
			_ = a.statusLabel.SetText("Ошибка")
			a.setProgress(0)
			a.appendLog("Ошибка: " + err.Error())
			a.showError(err.Error())
		}
	} else if res != nil {
		_ = a.progressBar.SetMarqueeMode(false)
		a.progressBar.SetRange(0, 100)
		a.progressBar.SetValue(100)
		a.lastOutput = res.Output
		a.openButton.SetEnabled(true)
		info := "Размер: " + humanSize(res.Size)
		if res.HasDuration {
			info += ", длительность: " + formatHMS(res.Duration)
		}
		_ = a.statusLabel.SetText("Готово — " + info)
		walk.MsgBox(
			a.mw,
			"Cut Video",
			fmt.Sprintf("Видео сохранено:\n%s\n\n%s", res.Output, info),
			walk.MsgBoxOK|walk.MsgBoxIconInformation,
		)
	}

	if a.closeAfterFinish {
		a.closeAfterFinish = false
		a.mw.Close()
	}
}

func runGUI() int {
	a := &guiApp{autoOutput: true}
	err := (&MainWindow{
		AssignTo: &a.mw,
		Title:    "Cut Video — обрезка и сжатие видео",
		MinSize:  Size{Width: 720, Height: 560},
		Size:     Size{Width: 780, Height: 640},
		Layout:   VBox{Margins: Margins{Left: 14, Top: 12, Right: 14, Bottom: 12}, Spacing: 8},
		OnDropFiles: func(files []string) {
			if len(files) == 0 || a.running {
				return
			}
			_ = a.sourceEdit.SetText(files[0])
			a.autoOutput = true
			a.updateDefaultOutput()
		},
		Children: []Widget{
			Label{
				Text: "Вставьте ссылку на запись или выберите видеофайл, укажите интервал — программа обрежет и сожмёт видео.",
				Font: Font{PointSize: 10, Bold: true},
			},
			Composite{
				Layout: Grid{Columns: 4, Spacing: 8, Margins: Margins{Left: 0, Top: 4, Right: 0, Bottom: 4}},
				Children: []Widget{
					Label{Text: "Ссылка или файл:"},
					LineEdit{
						AssignTo:          &a.sourceEdit,
						ColumnSpan:        2,
						CueBanner:         "https://... или путь к видеофайлу",
						OnEditingFinished: func() { a.updateDefaultOutput() },
					},
					PushButton{
						AssignTo:  &a.browseSourceBtn,
						Text:      "Выбрать файл...",
						OnClicked: func() { a.browseSource() },
					},

					Label{Text: "Начало:"},
					LineEdit{
						AssignTo:          &a.startEdit,
						CueBanner:         "например, 00:05:10",
						OnEditingFinished: func() { a.updateDefaultOutput() },
					},
					Label{Text: "Конец:"},
					LineEdit{
						AssignTo:          &a.endEdit,
						CueBanner:         "например, 00:06:00",
						OnEditingFinished: func() { a.updateDefaultOutput() },
					},

					Label{Text: "Сжатие:"},
					ComboBox{
						AssignTo:   &a.profileCombo,
						ColumnSpan: 3,
						Model: []string{
							"480p — компактный (рекомендуется, ~20 МБ на 13 мин)",
							"720p — компактный, качество выше",
							"Исходное разрешение и качество (standard)",
						},
					},

					Label{Text: "Сохранить в:"},
					LineEdit{
						AssignTo:   &a.outputEdit,
						ColumnSpan: 2,
						CueBanner:  "папка и имя файла .mp4 (можно оставить пустым — сохраним в «Видео»)",
						OnTextChanged: func() {
							if !a.settingOutput {
								a.autoOutput = false
							}
						},
					},
					PushButton{
						AssignTo:  &a.browseOutputBtn,
						Text:      "Куда сохранить...",
						OnClicked: func() { a.browseOutput() },
					},

					Label{
						Text:       "Форматы времени: 00:05:10, 5:10 или 1h2m3s. Конец не включается в результат.",
						ColumnSpan: 4,
					},
				},
			},
			Composite{
				Layout: HBox{Margins: Margins{Left: 0, Top: 2, Right: 0, Bottom: 2}, Spacing: 8},
				Children: []Widget{
					PushButton{
						AssignTo:  &a.runButton,
						Text:      "Обрезать и сжать",
						MinSize:   Size{Width: 170, Height: 34},
						OnClicked: func() { a.onRun() },
					},
					PushButton{
						AssignTo:  &a.cancelButton,
						Text:      "Отмена",
						MinSize:   Size{Width: 90, Height: 34},
						OnClicked: func() { a.onCancel() },
					},
					PushButton{
						AssignTo:  &a.openButton,
						Text:      "Открыть папку",
						MinSize:   Size{Width: 130, Height: 34},
						OnClicked: func() { a.openOutputFolder() },
					},
				},
			},
			Label{AssignTo: &a.statusLabel, Text: "Готово к работе"},
			ProgressBar{AssignTo: &a.progressBar, MinValue: 0, MaxValue: 100, Value: 0},
			Label{Text: "Журнал:"},
			TextEdit{
				AssignTo:      &a.logEdit,
				ReadOnly:      true,
				VScroll:       true,
				StretchFactor: 1,
				MinSize:       Size{Height: 190},
			},
		},
	}).Create()
	if err != nil {
		walk.MsgBox(nil, "Cut Video", "Не удалось создать окно: "+err.Error(), walk.MsgBoxOK|walk.MsgBoxIconError)
		return 1
	}

	_ = a.profileCombo.SetCurrentIndex(0)
	a.cancelButton.SetEnabled(false)
	a.openButton.SetEnabled(false)

	a.mw.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		if !a.running {
			return
		}
		if a.closeAfterFinish {
			*canceled = true
			return
		}
		ans := walk.MsgBox(
			a.mw,
			"Cut Video",
			"Идёт обработка видео. Прервать и закрыть программу?",
			walk.MsgBoxYesNo|walk.MsgBoxIconQuestion,
		)
		if ans == walk.DlgCmdYes {
			*canceled = true
			a.closeAfterFinish = true
			if a.cancel != nil {
				a.cancel()
			}
			_ = a.statusLabel.SetText("Отмена операции...")
			a.cancelButton.SetEnabled(false)
		} else {
			*canceled = true
		}
	})

	_ = a.sourceEdit.SetFocus()
	a.mw.Run()
	return 0
}

func main() {
	os.Exit(runGUI())
}
