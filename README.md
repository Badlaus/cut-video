# Cut Video

**Cut Video** — кроссплатформенная утилита для скачивания, обрезки и сжатия видео в MP4.  
Одна команда `video-cut` (Linux) или `video-cut.exe` (Windows): вы задаёте ссылку и интервал — получаете готовый компактный файл.

[Возможности](#возможности) · [Быстрый старт](#быстрый-старт) · [Linux](#установка-на-linux) · [Windows](#установка-на-windows) · [Использование](#использование) · [Профили сжатия](#профили-сжатия) · [Опции](#опции) · [Разработка](#разработка) · [Лицензия](#лицензия)

## Возможности

- **Ссылка или локальный файл.** Скачивает запись по ссылке через `yt-dlp` (прямые mp4, страницы, HLS и многое другое) или берёт видео с диска.
- **Точная обрезка.** Вырезает интервал `[START, END)` в MP4; по умолчанию начало и конец совпадают с заданным временем.
- **Сжатие по умолчанию.** Компактный профиль: до 480p, H.264 CRF 28, preset `veryfast`, AAC 96k. Запись 1080p уменьшается примерно в 10–11 раз и остаётся читаемой для лекций и видеоконференций.
- **BigBlueButton.** Ссылки `/playback/presentation/2.3/<id>` распознаются автоматически: находится прямая MP4-ссылка `/bbb-dl/<id>.mp4`. Если сервер поддерживает `Range`, `ffmpeg` читает только нужный фрагмент, не скачивая всю запись; если нет — файл скачивается целиком и обрезается локально.
- **Гибкие профили.** `compact` (по умолчанию), `standard` (полное качество), `auto`, а также ручные `--max-height`, `--crf`, `--preset`, `--audio-bitrate`.
- **Быстрый режим.** `--fast` — обрезка без перекодирования (stream copy).
- **Закрытые ресурсы.** Поддержка cookies из браузера или файла `cookies.txt`.
- **Windows без установки.** Портативный архив с `video-cut.exe`, `ffmpeg.exe`, `ffprobe.exe`, `yt-dlp.exe`: не нужны Python, .NET или права администратора. При двойном клике открывается пошаговый мастер.

## Быстрый старт

Linux:

```bash
video-cut "https://example.com/record" 01:26:40 01:39:30 ~/Videos/clip.mp4
```

Windows (cmd):

```cmd
video-cut.exe "https://example.com/record" 01:26:40 01:39:30 "%USERPROFILE%\Videos\clip.mp4"
```

По умолчанию результат сохраняется в формате MP4 и сжимается до 480p.

## Установка на Linux

### Требования

- Python 3.10+ (используется только стандартная библиотека);
- `ffmpeg` и `ffprobe`;
- `yt-dlp` — нужен только для скачивания по ссылкам (для локальных файлов не требуется).

Установка зависимостей:

| Дистрибутив | Команда |
| --- | --- |
| Arch Linux / Omarchy | `sudo pacman -S python ffmpeg yt-dlp` |
| Ubuntu / Debian | `sudo apt update && sudo apt install python3 ffmpeg yt-dlp` |
| Fedora | `sudo dnf install python3 ffmpeg yt-dlp` |

### Установка из репозитория

```bash
git clone https://github.com/Badlaus/cut-video.git
cd cut-video
install -Dm755 linux/video-cut ~/.local/bin/video-cut
```

Если каталога `~/.local/bin` нет в `PATH`, добавьте его (для bash):

```bash
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc
source ~/.bashrc
```

Для zsh используйте `~/.zshrc`.

### Установка одной командой (без git)

```bash
mkdir -p ~/.local/bin
curl -fsSL https://raw.githubusercontent.com/Badlaus/cut-video/main/linux/video-cut \
  -o ~/.local/bin/video-cut
chmod +x ~/.local/bin/video-cut
```

### Проверка

```bash
video-cut --version
# video-cut 1.3
```

## Установка на Windows

### Требования

- Windows 10 или 11, 64-бит;
- около 250 МБ свободного места;
- интернет — для скачивания по ссылкам (локальные файлы обрабатываются офлайн).

Python, .NET и `ffmpeg` отдельно устанавливать **не нужно** — всё входит в архив.

### Установка

1. Скачайте архив: [**video-cut-windows-x64.zip**](https://github.com/Badlaus/cut-video/releases/download/v1.3/video-cut-windows-x64.zip) (~103 МБ). Все релизы — на странице [Releases](https://github.com/Badlaus/cut-video/releases).
2. Распакуйте архив **целиком** в отдельную папку, например `C:\video-cut`. Все файлы должны лежать рядом:

   | Файл | Назначение |
   | --- | --- |
   | `video-cut.exe` | сама программа |
   | `ffmpeg.exe` | кодирование и обрезка видео |
   | `ffprobe.exe` | определение длительности и параметров |
   | `yt-dlp.exe` | скачивание записей по ссылкам |
   | `README.txt` | инструкция для пользователей |
   | `LICENSES\` | лицензии входящих компонентов |

3. Запустите `video-cut.exe` — установка не требуется.

> **SmartScreen.** При первом запуске Windows может показать окно «Система Windows защитила ваш компьютер», так как файл не подписан цифровым сертификатом. Нажмите **«Подробнее» → «Выполнить в любом случае»**.

Не запускайте `video-cut.exe` прямо изнутри zip-архива — сначала распакуйте его.

### Проверка

В командной строке в папке программы:

```cmd
video-cut.exe --version
```

### Использование без командной строки

- **Двойной клик по `video-cut.exe`** — пошаговый мастер: вставьте ссылку или путь к файлу, укажите начало и конец фрагмента, нажмите Enter, чтобы принять путь сохранения. По умолчанию файл предлагается сохранить в папку «Видео» (`C:\Users\<Имя>\Videos`). Окно не закрывается сразу после завершения.
- **Перетащите видеофайл** мышкой на `video-cut.exe` — мастер сразу спросит начало, конец и куда сохранить.

## Использование

```text
video-cut URL START END [OUTPUT] [опции]
video-cut URL START END -o OUTPUT [опции]
video-cut --help
```

- `URL` — ссылка на запись или путь к локальному файлу;
- `START`, `END` — начало и конец фрагмента; `END` не включается;
- `OUTPUT` — путь к итоговому MP4 (можно последним аргументом или через `-o`);
- форматы времени: `SS`, `MM:SS`, `HH:MM:SS` или `1h2m3s` (можно дробные секунды, например `5:10.5`).

Если `OUTPUT` не указан, файл создаётся в текущей папке с именем `<название>_<start>-<end>.mp4`. При совпадении имени добавляется суффикс `_2`, `_3`, …; явно указанный существующий файл не перезаписывается без `--force`.

### Примеры

Linux:

```bash
# Вырезать интервал, имя файла построится автоматически
video-cut "https://example.com/record" 00:05:10 00:06:00

# Со своим именем файла
video-cut "https://example.com/record" 5:10 6:00 ~/Videos/clip.mp4
video-cut "https://example.com/record" 5:10 6:00 -o ~/Videos/clip.mp4

# Локальный файл
video-cut ~/Downloads/record.mp4 10 25

# BigBlueButton: нужный фрагмент без скачивания всей записи
video-cut "https://skynet.tusur.ru/playback/presentation/2.3/<id>" 01:26:40 01:39:30 ~/Videos/lecture.mp4
```

Windows (cmd):

```cmd
video-cut.exe "https://example.com/record" 01:26:40 01:39:30 "%USERPROFILE%\Videos\clip.mp4"
video-cut.exe "C:\Видео\record.mp4" 10 25 clip.mp4
video-cut.exe "https://example.com/record" 01:26:40 01:39:30 clip_720.mp4 --max-height 720
```

Windows (PowerShell):

```powershell
.\video-cut.exe "https://example.com/record" 01:26:40 01:39:30 "$env:USERPROFILE\Videos\clip.mp4"
```

### BigBlueButton и прямые ссылки

Ссылки вида `https://host/playback/presentation/2.3/<id>` поддерживаются автоматически:

- программа проверяет прямую MP4-ссылку `/bbb-dl/<id>.mp4`;
- если сервер поддерживает `Range`, `ffmpeg` читает по HTTP только нужный диапазон (плюс небольшой преролл до ключевого кадра) — вся многогигабайтная запись не скачивается;
- если `Range` не поддерживается, файл целиком скачивается через `yt-dlp` и обрезается локально.

Для обычной прямой ссылки на медиафайл (`https://.../video.mp4`) потоковое чтение можно включить флагом `--stream`.

### Закрытые ресурсы

Если ресурс требует входа, передайте cookies браузера или файл `cookies.txt`:

```bash
video-cut "URL" 0 60 clip.mp4 --cookies-from-browser firefox
video-cut "URL" 0 60 clip.mp4 --cookies ~/cookies.txt
```

На Windows доступны `firefox`, `chrome`, `edge`, `brave` и другие браузеры, поддерживаемые `yt-dlp`. На время извлечения cookies браузер лучше закрыть.

## Профили сжатия

| Профиль | Разрешение | Видео | Звук | Когда используется |
| --- | --- | --- | --- | --- |
| `compact` | до 480p (пропорционально, без увеличения) | H.264 CRF 28, preset `veryfast` | AAC 96k | **по умолчанию** для всех источников |
| `standard` | исходное | H.264 CRF 20, preset `medium` | AAC 192k | вручную через `--profile standard` |
| `auto` | зависит от источника | — | — | `compact` для BigBlueButton, иначе `standard` |

Ориентир по размеру: запись 12:50 (1080p, 238 МБ) → `compact` 480p — **21,6 МБ** (~в 11 раз меньше), 720p — 32 МБ.

Отдельные параметры переопределяют значения профиля:

```bash
# 720p с компактным качеством
video-cut "URL" 01:26:40 01:39:30 clip_720.mp4 --max-height 720

# Ещё компактнее
video-cut "URL" 01:26:40 01:39:30 clip_360.mp4 --max-height 360 --crf 30

# Исходное разрешение и прежнее качество
video-cut "URL" 01:26:40 01:39:30 clip_hq.mp4 --profile standard

# Исходное качество, но 720p
video-cut "URL" 01:26:40 01:39:30 clip_std720.mp4 --profile standard --max-height 720
```

> `--fast` (без перекодирования) не сжимает и не масштабирует видео. В компактном профиле он не используется; для него укажите `--profile standard --fast`.

## Опции

| Опция | Назначение |
| --- | --- |
| `-o, --output FILE` / `OUTPUT` | путь к итоговому MP4 |
| `--out-dir DIR` | папка для файла, если не задан `OUTPUT`/`-o` |
| `--profile auto\|compact\|standard` | профиль сжатия (по умолчанию `compact`) |
| `--max-height N` | ограничить высоту видео N пикселями (compact: 480, standard: 0 — без масштабирования) |
| `--crf N` | качество H.264, 0–51; меньше — лучше (compact: 28, standard: 20) |
| `--preset NAME` | скорость/сжатие x264: `ultrafast` … `medium` … `veryslow` (compact: `veryfast`, standard: `medium`) |
| `--audio-bitrate RATE` | битрейт AAC (compact: `96k`, standard: `192k`) |
| `--stream` | читать прямой http(s)-медиафайл через `ffmpeg` без полной загрузки |
| `--fast` | обрезка stream copy без перекодирования; не сочетается с уменьшением разрешения |
| `--cookies FILE` | файл `cookies.txt` для `yt-dlp` |
| `--cookies-from-browser BROWSER` | взять cookies из браузера (`firefox`, `chrome`, `chromium`, `brave`, `edge`, …) |
| `--yt-dlp-arg ARG` | дополнительный аргумент `yt-dlp` (можно повторять) |
| `--force` | перезаписать существующий `OUTPUT` |
| `-h, --help` | справка |
| `--version` | версия программы |

### Особенности `--fast`

Обрезка идёт без перекодирования и почти мгновенно. Старт привязан к предыдущему ключевому кадру: в MP4 прописывается edit list, поэтому плееры начинают воспроизведение с заданной секунды, но в файле остаётся небольшой преролл (обычно до 1–2 с), а длительность может отличаться на доли секунды. Если нужна гарантированная точность в любом сервисе — используйте режим по умолчанию.

## Разработка

### Структура репозитория

```text
linux/video-cut           Python-версия для Linux (стандартная библиотека + ffmpeg/ffprobe/yt-dlp)
windows/src/              Go-исходники video-cut.exe
windows/README.txt        инструкция, которая кладётся в Windows-архив
README.md                 этот файл
LICENSE                   лицензия MIT
```

### Linux-версия

`linux/video-cut` — один исполняемый файл на Python без сторонних зависимостей. Достаточно `python3`, `ffmpeg`, `ffprobe`; для ссылок — `yt-dlp`.

### Сборка Windows-версии

`video-cut.exe` написан на Go (без cgo) и кросс-компилируется с Linux:

```bash
cd windows/src
gofmt -w *.go
go vet ./...
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o video-cut.exe .
```

Для работы `video-cut.exe` рядом должны лежать `ffmpeg.exe`, `ffprobe.exe` и `yt-dlp.exe` (программа ищет их в своей папке, затем в `PATH`). Для сборки релизного архива используются:

- Go 1.27+;
- FFmpeg 9.1 essentials build с [gyan.dev](https://www.gyan.dev/ffmpeg/builds/) (`ffmpeg.exe`, `ffprobe.exe`);
- [yt-dlp.exe](https://github.com/yt-dlp/yt-dlp/releases/latest) для Windows.

Если сайт перестал поддерживаться `yt-dlp`, замените `yt-dlp.exe` на свежий из релизов `yt-dlp`.

## Лицензия

Код проекта распространяется по лицензии [MIT](LICENSE).

В Windows-архив входят сторонние компоненты со своими лицензиями (файлы лежат в `LICENSES/`):

- **FFmpeg** — GPL v3 (сборка essentials с gyan.dev);
- **yt-dlp** — Unlicense (общественное достояние).
