package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/image/draw"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/videoengine"
)

// The command "workcore video" is the program of the library skills of video production (D-196): it draws scenes written in
// JavaScript (each in the sandbox of the engine), speaks narration with the voices of the toolset, mixes, cuts, joins, reframes
// and checks films with the ffmpeg of the toolset, and shows frames to the agent as images. A role runs it as its tool on the
// owner's computer with the place it may use (the same environment as "workcore doc"); every new file is created beside the
// others and never over an existing one. Its messages are in Russian: the agent reads them and the owner may see them.

const videoUsage = "использование: workcore video <подкоманда> …\n" +
	"  doctor                               состояние видеоинструментов этого компьютера\n" +
	"  setup                                установить их сейчас (владелец, в терминале; ядро ставит их само)\n" +
	"  kit list | kit <набор> <новый каталог>  стартовые проекты: сцена, данные, озвучка, план сведения\n" +
	"  inspect <сцена.js>                   размер, частота, длительность, кадры сцены; ошибки её кода\n" +
	"  look <сцена.js|видео> <время|список|sheet>  кадры картинкой для агента (инструмент с изображением)\n" +
	"  frame <сцена.js|видео> <время> <новый.png>  один кадр в файл: обложка, превью\n" +
	"  render <сцена.js> <новый.mp4> [с] [по]  нарисовать сцену в видео без звука\n" +
	"  voice <реплики.json|.txt> <новый.wav> [голос]  озвучка диктором; рядом — .srt с субтитрами\n" +
	"  sound <вид> <новый.wav> [секунды]    звук: click keys pop whoosh ding thud bed room\n" +
	"  mix <видео> <план.json> <новый.mp4>  свести звуки под картинку и выровнять громкость\n" +
	"  probe <файл>                         длительность, размер, кодеки, громкость\n" +
	"  check <видео> [площадка]              проверка перед сдачей: youtube shorts reels tiktok telegram x\n" +
	"  cut <видео> <с> <по> <новый.mp4>      вырезать часть\n" +
	"  join <список> <новый.mp4> [переход]  склеить: [\"a.mp4\",\"b.mp4\"] или файл .txt/.json; переход — секунды наплыва\n" +
	"  fit <видео> <16:9|9:16|1:1|4:5|720p> <новый.mp4> [pad|crop|bars]  перекадрировать под площадку\n" +
	"  captions <видео> <субтитры.srt|.ass> <новый.mp4> [bottom|short]  вшить субтитры\n" +
	"Пути — как у workcore doc: от корня папки работы (у роли без неё — от области хода) или полные внутри них.\n" +
	"Существующий файл не перезаписывается.\n"

// videoLimits.
const (
	maxMediaBytes  = 4 << 30
	maxPlanBytes   = 256 << 10
	maxScriptBytes = 512 << 10
	// renderBudget is how long a render draws when a role runs it: the run of a tool has 90 s, the encoder and the copy need the rest.
	renderBudget = 62 * time.Second
	lookMaxSide  = 1280
	lookMaxCount = 12
)

func sceneExts() []string { return []string{".js"} }

func videoExts() []string { return []string{".mp4", ".mov", ".m4v", ".webm", ".mkv"} }

func audioExts() []string { return []string{".wav", ".mp3", ".m4a", ".aac", ".ogg", ".flac", ".opus"} }

func dataExts() []string {
	return []string{".json", ".txt", ".md", ".csv", ".png", ".jpg", ".jpeg", ".webp", ".svg", ".ttf", ".otf"}
}

// videoCommand runs "workcore video" with the environment of this process.
func videoCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runVideo(ctx, args, stdout, stderr, docEnv{lookup: os.LookupEnv, getwd: os.Getwd})
}

func runVideo(ctx context.Context, args []string, stdout, stderr io.Writer, env docEnv) int {
	want := map[string]int{
		"doctor": 0, "setup": 0, "kit": 1, "inspect": 1, "look": 2, "frame": 3, "render": 2, "voice": 2, "sound": 2,
		"mix": 3, "probe": 1, "check": 1, "cut": 4, "join": 2, "fit": 3, "captions": 3,
	}
	optional := map[string]int{"kit": 1, "render": 2, "voice": 1, "sound": 1, "check": 1, "join": 1, "fit": 1, "captions": 1}
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		say(stdout, "%s", videoUsage)
		if len(args) == 0 {
			return exitUsage
		}
		return exitOK
	}
	n, known := want[args[0]]
	if !known {
		say(stderr, "workcore video: нет подкоманды %q\n%s", args[0], videoUsage)
		return exitUsage
	}
	if given := len(args) - 1; given < n || given > n+optional[args[0]] {
		say(stderr, "workcore video %s: нужно аргументов: %d, дано: %d\n%s", args[0], n, given, videoUsage)
		return exitUsage
	}
	place, manual, err := docPlaceFrom(env)
	defer place.close()
	v := &videoRun{ctx: ctx, place: place, manual: manual, stdout: stdout, stderr: stderr}
	if err == nil {
		err = v.run(args[0], args[1:])
	}
	if err != nil {
		var f *docFailure
		if !errors.As(err, &f) {
			f = &docFailure{code: exitFailure, msg: err.Error()}
		}
		say(stderr, "workcore video %s: %s\n", args[0], nameText(oneLineText(f.msg)))
		return f.code
	}
	return exitOK
}

type videoRun struct {
	ctx    context.Context
	place  docPlace
	manual bool
	stdout io.Writer
	stderr io.Writer
	tmp    string
}

func (v *videoRun) out(format string, args ...any) { say(v.stdout, format+"\n", args...) }

func (v *videoRun) run(cmd string, a []string) error {
	defer func() {
		if v.tmp != "" {
			_ = os.RemoveAll(v.tmp)
		}
	}()
	opt := func(i int) string {
		if i < len(a) {
			return strings.TrimSpace(a[i])
		}
		return ""
	}
	switch cmd {
	case "doctor":
		return v.doctor()
	case "setup":
		return v.setup()
	case "kit":
		return v.kit(a[0], opt(1))
	case "inspect":
		return v.inspect(a[0])
	case "look":
		return v.look(a[0], a[1])
	case "frame":
		return v.frame(a[0], a[1], a[2])
	case "render":
		return v.render(a[0], a[1], opt(2), opt(3))
	case "voice":
		return v.voice(a[0], a[1], opt(2))
	case "sound":
		return v.sound(a[0], a[1], opt(2))
	case "mix":
		return v.mix(a[0], a[1], a[2])
	case "probe":
		return v.probe(a[0])
	case "check":
		return v.check(a[0], opt(1))
	case "cut":
		return v.cut(a[0], a[1], a[2], a[3])
	case "join":
		return v.join(a[0], a[1], opt(2))
	case "fit":
		return v.fit(a[0], a[1], a[2], opt(3))
	default:
		return v.captions(a[0], a[1], a[2], opt(3))
	}
}

// toolsRoot is where the toolsets of this computer live.
func toolsRoot() (string, bool) {
	return videoengine.ToolsRoot(programHomeOf(os.Executable), homeDir())
}

// toolset returns the installed toolset or a refusal that says what to do.
func (v *videoRun) toolset() (videoengine.Toolset, error) {
	root, _ := toolsRoot()
	if root == "" {
		return videoengine.Toolset{}, refused("домашний каталог неизвестен: видеоинструментам негде лежать")
	}
	t, err := videoengine.Locate(root)
	if err == nil {
		return t, nil
	}
	if videoengine.Installing(root) {
		return t, refused("видеоинструменты (ffmpeg, голоса) сейчас устанавливаются на этом компьютере: повтори через несколько минут; сцены уже можно смотреть (video_inspect, video_look)")
	}
	return t, refused("видеоинструменты (ffmpeg, голоса) на этом компьютере не установлены: ядро ставит их при запуске; владелец может поставить их сам командой «workcore video setup». Сцены можно смотреть и без них (video_inspect, video_look)")
}

func (v *videoRun) media() (videoengine.Media, videoengine.Toolset, error) {
	t, err := v.toolset()
	if err != nil {
		return videoengine.Media{}, t, err
	}
	ff, err := t.FFmpeg()
	if err == nil {
		var fp string
		if fp, err = t.FFprobe(); err == nil {
			return videoengine.Media{FFmpeg: ff, FFprobe: fp}, t, nil
		}
	}
	if errors.Is(err, videoengine.ErrTampered) {
		return videoengine.Media{}, t, refused("установленный видеоинструмент не совпадает со своим отпечатком и не запускается: владельцу — удалить %s и выполнить «workcore video setup»", t.Dir)
	}
	return videoengine.Media{}, t, refused("видеоинструменты неполны: %s", errText(err))
}

// scratch is a private directory of this run for the files the programs write before they are copied to their place.
func (v *videoRun) scratch() (string, error) {
	if v.tmp == "" {
		d, err := os.MkdirTemp("", "breans-video-")
		if err != nil {
			return "", broken("нет временного каталога: %s", errText(err))
		}
		v.tmp = d
	}
	return v.tmp, nil
}

// target checks a new file: its extension one of exts.
func (v *videoRun) target(arg string, exts []string) (*docTarget, error) {
	ext := lowerExt(arg)
	if !slices.Contains(exts, ext) {
		return nil, refused("новый файл здесь — %s, а не %q", strings.Join(exts, ", "), filepath.Base(arg))
	}
	return writeTarget(v.place, arg, ext)
}

// deliver copies a file the programs wrote into the new file of t.
func deliver(t *docTarget, src string) error {
	in, err := os.Open(src) //nolint:gosec // src is the output the programs wrote into the private scratch directory
	if err != nil {
		return broken("программа не записала результат: %s", errText(err))
	}
	defer func() { _ = in.Close() }()
	f, err := t.dir.OpenFile(t.base, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
	if errors.Is(err, os.ErrExist) {
		return refused("файл %s уже есть: существующий файл не перезаписывается, выбери новое имя", nameText(t.arg))
	}
	if err != nil {
		return broken("файл %s не создан: %s", nameText(t.arg), errText(err))
	}
	if _, err := io.Copy(f, in); err != nil {
		_ = f.Close()
		_ = t.dir.Remove(t.base)
		return broken("файл %s не записан: %s", nameText(t.arg), errText(err))
	}
	if err := f.Close(); err != nil {
		_ = t.dir.Remove(t.base)
		return broken("файл %s не записан: %s", nameText(t.arg), errText(err))
	}
	return nil
}

// produce runs make with a scratch path of the extension of t and copies the result into t.
func (v *videoRun) produce(t *docTarget, build func(path string) error) error {
	dir, err := v.scratch()
	if err != nil {
		return err
	}
	p := filepath.Join(dir, "out-"+strconv.FormatInt(time.Now().UnixNano(), 36)+lowerExt(t.base))
	if err := build(p); err != nil {
		return err
	}
	return deliver(t, p)
}

// mediaFailure turns an error of a program into a failure the agent can act on.
func mediaFailure(what string, err error) error {
	if _, ok := errors.AsType[*docFailure](err); ok {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return broken("%s: время вызова кончилось — возьми часть покороче", what)
	}
	return broken("%s: %s", what, oneLineText(err.Error()))
}

// sceneFiles reads the files a scene names, beside the scene, under the rules of the place.
type sceneFiles struct {
	place docPlace
	dir   string
}

func (s sceneFiles) Read(name string, limit int64) ([]byte, error) {
	data, _, err := readSource(s.place, filepath.Join(s.dir, filepath.FromSlash(name)), dataExts(), limit)
	if err != nil {
		if f, ok := errors.AsType[*docFailure](err); ok {
			return nil, errors.New(f.msg)
		}
	}
	return data, err
}

func (v *videoRun) sceneJob(arg string) (videoengine.Job, string, error) {
	src, shown, err := readSource(v.place, arg, sceneExts(), videoengine.MaxSceneBytes)
	if err != nil {
		return videoengine.Job{}, "", err
	}
	return videoengine.Job{Name: filepath.Base(arg), Source: src, Files: sceneFiles{place: v.place, dir: filepath.Dir(arg)}}, shown, nil
}

func (v *videoRun) studio() (*videoengine.Studio, error) {
	cache := ""
	if root, _ := toolsRoot(); root != "" {
		if err := os.MkdirAll(filepath.Join(root, "cache"), 0o700); err == nil {
			cache = filepath.Join(root, "cache")
		}
	}
	s, err := videoengine.NewStudio(v.ctx, cache)
	if err != nil {
		return nil, broken("движок видео не запустился: %s", errText(err))
	}
	return s, nil
}

// sceneFailure explains a fault of the scene so the agent can fix its code.
func sceneFailure(err error) error {
	if se, ok := errors.AsType[*videoengine.SceneError](err); ok {
		return refused("ошибка сцены: %s", se.Msg)
	}
	return mediaFailure("сцена", err)
}

func seconds(s, what string) (float64, error) {
	s = strings.TrimSuffix(strings.TrimSpace(strings.ReplaceAll(s, ",", ".")), "s")
	if m, sec, ok := strings.Cut(s, ":"); ok {
		mm, err1 := strconv.Atoi(m)
		ss, err2 := strconv.ParseFloat(sec, 64)
		if err1 == nil && err2 == nil && mm >= 0 && ss >= 0 && ss < 60 {
			return float64(mm)*60 + ss, nil
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 || math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, refused("%s — секунды числом (12.5) или мм:сс (1:05.5), дано %q", what, s)
	}
	return f, nil
}

// toolsState says in one line whether the video tools of this computer are ready.
func toolsState() string {
	root, _ := toolsRoot()
	if _, ok := videoengine.Pins(videoengine.Target()); !ok || root == "" {
		return "для этой платформы нет: доступны только сцены (inspect, look, frame по .js)"
	}
	t, err := videoengine.Locate(root)
	switch {
	case err != nil && videoengine.Installing(root):
		return "устанавливаются сейчас — повтори через несколько минут"
	case err != nil:
		return "не установлены — ядро ставит их при запуске; владелец может выполнить «workcore video setup»"
	}
	for _, f := range []func() (string, error){t.FFmpeg, t.FFprobe, t.Speech} {
		if _, err := f(); err != nil {
			return "повреждены (" + errText(err) + ") — владельцу: «workcore video setup» после удаления " + t.Dir
		}
	}
	return "готовы (ffmpeg, ffprobe, голоса " + voiceList() + ")"
}

func voiceList() string {
	var ids []string
	for _, v := range videoengine.Voices() {
		ids = append(ids, v.ID)
	}
	return strings.Join(ids, ", ")
}

func (v *videoRun) doctor() error {
	root, installed := toolsRoot()
	v.out("Платформа: %s; программа: %s", videoengine.Target(), map[bool]string{true: "установленная «Мой компьютер»", false: "сборка разработчика"}[installed])
	if _, ok := videoengine.Pins(videoengine.Target()); !ok {
		v.out("Видеоинструментов для этой платформы нет: доступны только сцены и кадры (inspect, look, frame сцены).")
		return nil
	}
	v.out("Каталог инструментов: %s, версия набора %s", root, videoengine.ToolsetVersion)
	t, err := videoengine.Locate(root)
	switch {
	case err != nil && videoengine.Installing(root):
		v.out("Состояние: устанавливаются сейчас.")
		return nil
	case err != nil:
		v.out("Состояние: не установлены. Ядро ставит их при запуске; вручную — «workcore video setup» (около 220 МБ).")
		return nil
	}
	for _, c := range []struct {
		name string
		f    func() (string, error)
	}{{"ffmpeg", t.FFmpeg}, {"ffprobe", t.FFprobe}, {"речь (sherpa-onnx)", t.Speech}} {
		if _, err := c.f(); err != nil {
			v.out("%s: НЕ ГОТОВ — %s", c.name, errText(err))
		} else {
			v.out("%s: готов, отпечаток совпадает", c.name)
		}
	}
	for _, vc := range videoengine.Voices() {
		v.out("Голос %s — %s", vc.ID, vc.Title)
	}
	v.out("Шрифты сцен: %s", strings.Join(videoengine.Families(), ", "))
	return nil
}

func (v *videoRun) setup() error {
	root, _ := toolsRoot()
	if root == "" {
		return refused("домашний каталог неизвестен")
	}
	t, err := videoengine.Ensure(v.ctx, root, videoengine.Client(), func(line string) { v.out("%s", line) })
	if err != nil {
		return broken("установка не удалась: %s — проверь сеть и повтори; скачанное не сохраняется, пока не совпадёт с отпечатком", errText(err))
	}
	v.out("Готово: %s", t.Dir)
	return nil
}

// startVideoTools installs the video toolset in the background when the work core of the installed program starts (D-196): the
// tools come with the core on every computer, downloaded from their authors and checked against the pins of this release.
func startVideoTools(ctx context.Context, logger *slog.Logger) {
	root, installed := toolsRoot()
	if !installed || root == "" {
		return
	}
	if _, ok := videoengine.Pins(videoengine.Target()); !ok {
		return
	}
	if _, err := videoengine.Locate(root); err == nil {
		return
	}
	go func() {
		for attempt := 0; ; attempt++ {
			_, err := videoengine.Ensure(ctx, root, videoengine.Client(), func(line string) {
				logger.InfoContext(ctx, "video tools", slog.String("progress", line))
			})
			if err == nil || ctx.Err() != nil {
				return
			}
			logger.WarnContext(ctx, "video tools were not installed", slog.Any("error", err), slog.Int("attempt", attempt+1))
			select {
			case <-ctx.Done():
				return
			case <-time.After(min(time.Duration(attempt+1)*10*time.Minute, 6*time.Hour)):
			}
		}
	}()
}

func (v *videoRun) kit(name, folder string) error {
	if name == "list" {
		for _, k := range videoengine.Kits() {
			v.out("%s — %s", k.Name, k.About)
		}
		v.out("Развернуть: video_kit <набор> <новый каталог>.")
		v.out("Видеоинструменты: %s", toolsState())
		return nil
	}
	files, ok := videoengine.KitFiles(name)
	if !ok {
		var names []string
		for _, k := range videoengine.Kits() {
			names = append(names, k.Name)
		}
		return refused("нет набора %q; есть: %s", name, strings.Join(names, ", "))
	}
	if folder == "" {
		return refused("назови новый каталог для набора")
	}
	if lowerExt(folder) != "" {
		return refused("имя каталога — без точки, дано %q", filepath.Base(folder))
	}
	t, err := writeTarget(v.place, folder, "")
	if err != nil {
		return err
	}
	defer t.close()
	if err := t.dir.Mkdir(t.base, 0o755); err != nil {
		return broken("каталог %s не создан: %s", nameText(folder), errText(err))
	}
	dir, err := t.dir.OpenRoot(t.base)
	if err != nil {
		return broken("каталог %s не открыт: %s", nameText(folder), errText(err))
	}
	defer func() { _ = dir.Close() }()
	for _, n := range videoengine.SortedNames(files) {
		if strings.Contains(n, "/") {
			continue
		}
		f, err := dir.OpenFile(n, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
		if err != nil {
			return broken("файл %s не создан: %s", n, errText(err))
		}
		_, werr := f.Write(files[n])
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return broken("файл %s не записан: %s", n, errText(werr))
		}
		v.out("%s/%s", strings.TrimSuffix(t.shown, " (в папке работы)"), n)
	}
	v.out("Набор %s развёрнут. Начни с README.md этого каталога.", name)
	return nil
}

func (v *videoRun) inspect(arg string) error {
	job, shown, err := v.sceneJob(arg)
	if err != nil {
		return err
	}
	st, err := v.studio()
	if err != nil {
		return err
	}
	defer func() { _ = st.Close(v.ctx) }()
	s, err := st.Inspect(v.ctx, job)
	if err != nil {
		return sceneFailure(err)
	}
	v.out("%s: %d×%d, %s к/с, %.2f с, %d кадров, фон %s", shown, s.Width, s.Height, strconv.FormatFloat(s.FPS, 'f', -1, 64), s.Duration, s.Frames(), orDash(s.Background))
	if s.Grain > 0 {
		v.out("Зерно плёнки: %.1f", s.Grain)
	}
	if len(s.Fonts) > 0 {
		v.out("Свои шрифты: %s", strings.Join(s.Fonts, ", "))
	}
	imgs, _, err := st.Still(v.ctx, job, []float64{0, s.Duration / 2, max(0, s.Duration-1/s.FPS)})
	if err != nil {
		return sceneFailure(err)
	}
	v.out("Первый, средний и последний кадры рисуются (%d). Посмотреть: video_look %s sheet.", len(imgs), arg)
	return nil
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// times reads "sheet", a list "1,4.5,9" or one time, for a film of duration seconds.
func times(spec string, duration float64) (at []float64, sheet bool, err error) {
	spec = strings.TrimSpace(spec)
	if spec == "sheet" || spec == "лист" {
		var out []float64
		for i := range 9 {
			out = append(out, duration*(float64(i)+0.5)/9)
		}
		return out, true, nil
	}
	parts := strings.FieldsFunc(spec, func(r rune) bool { return r == ';' || r == ' ' || r == '|' })
	if len(parts) == 1 && strings.Count(spec, ",") > 0 && !strings.Contains(spec, ".") {
		parts = strings.Split(spec, ",")
	} else if len(parts) == 1 && strings.Count(spec, ",") > 1 {
		parts = strings.Split(spec, ",")
	}
	if len(parts) > lookMaxCount {
		return nil, false, refused("не больше %d моментов за раз", lookMaxCount)
	}
	var out []float64
	for _, p := range parts {
		t, err := seconds(p, "время")
		if err != nil {
			return nil, false, err
		}
		if duration > 0 && t > duration {
			return nil, false, refused("момент %.2f с позже конца (%.2f с)", t, duration)
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil, false, refused("назови время: 12.5, список 1;4.5;9 или sheet")
	}
	return out, len(out) > 1, nil
}

// pictures returns the pictures of a scene or a video at spec.
func (v *videoRun) pictures(arg, spec string) ([]image.Image, []float64, error) {
	if lowerExt(arg) == ".js" {
		job, _, err := v.sceneJob(arg)
		if err != nil {
			return nil, nil, err
		}
		st, err := v.studio()
		if err != nil {
			return nil, nil, err
		}
		defer func() { _ = st.Close(v.ctx) }()
		s, err := st.Inspect(v.ctx, job)
		if err != nil {
			return nil, nil, sceneFailure(err)
		}
		at, _, err := times(spec, s.Duration)
		if err != nil {
			return nil, nil, err
		}
		imgs, _, err := st.Still(v.ctx, job, at)
		if err != nil {
			return nil, nil, sceneFailure(err)
		}
		out := make([]image.Image, len(imgs))
		for i, im := range imgs {
			out[i] = im
		}
		return out, at, nil
	}
	m, _, err := v.media()
	if err != nil {
		return nil, nil, err
	}
	f, _, err := openSource(v.place, arg, videoExts(), maxMediaBytes)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := m.Probe(v.ctx, f)
	if err != nil {
		return nil, nil, mediaFailure("файл не читается как видео", err)
	}
	if !info.HasVideo {
		return nil, nil, refused("в файле нет картинки")
	}
	at, _, err := times(spec, info.Duration)
	if err != nil {
		return nil, nil, err
	}
	for i := range at {
		at[i] = min(at[i], max(0, info.Duration-0.05))
	}
	imgs, err := m.Frames(v.ctx, f, at)
	if err != nil {
		return nil, nil, mediaFailure("кадры не извлечены", err)
	}
	return imgs, at, nil
}

func (v *videoRun) look(arg, spec string) error {
	imgs, at, err := v.pictures(arg, spec)
	if err != nil {
		return err
	}
	var img image.Image
	if len(imgs) == 1 {
		img = shrink(imgs[0], lookMaxSide)
	} else {
		cols := 3
		if len(imgs) <= 4 {
			cols = len(imgs)
		}
		b := imgs[0].Bounds()
		cw := 480
		if b.Dy() > b.Dx() {
			cw = 300
			cols = min(len(imgs), 5)
		}
		img = videoengine.Sheet(imgs, cols, cw)
	}
	var buf bytes.Buffer
	if err := videoengine.EncodePNG(&buf, img); err != nil {
		return broken("картинка не собрана: %s", errText(err))
	}
	env, _ := json.Marshal(map[string]string{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(buf.Bytes())})
	say(v.stdout, "%s", env)
	var marks []string
	for _, t := range at {
		marks = append(marks, strconv.FormatFloat(t, 'f', 2, 64))
	}
	say(v.stderr, "кадры (слева направо, сверху вниз), с: %s\n", strings.Join(marks, ", "))
	return nil
}

func shrink(img image.Image, side int) image.Image {
	b := img.Bounds()
	if b.Dx() <= side && b.Dy() <= side {
		return img
	}
	scale := float64(side) / float64(max(b.Dx(), b.Dy()))
	out := image.NewRGBA(image.Rect(0, 0, int(float64(b.Dx())*scale), int(float64(b.Dy())*scale)))
	draw.CatmullRom.Scale(out, out.Bounds(), img, b, draw.Src, nil)
	return out
}

func (v *videoRun) frame(arg, at, output string) error {
	if strings.Contains(at, ",") || strings.Contains(at, ";") || at == "sheet" {
		return refused("frame пишет один кадр: назови одно время")
	}
	t, err := v.target(output, []string{".png"})
	if err != nil {
		return err
	}
	defer t.close()
	imgs, ts, err := v.pictures(arg, at)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := videoengine.EncodePNG(&buf, imgs[0]); err != nil {
		return broken("кадр не собран: %s", errText(err))
	}
	if err := createNew(t, buf.Bytes()); err != nil {
		return err
	}
	b := imgs[0].Bounds()
	v.out("Кадр %.2f с, %d×%d: %s", ts[0], b.Dx(), b.Dy(), t.shown)
	return nil
}

func (v *videoRun) render(arg, output, fromArg, toArg string) error {
	m, _, err := v.media()
	if err != nil {
		return err
	}
	t, err := v.target(output, []string{".mp4"})
	if err != nil {
		return err
	}
	defer t.close()
	job, _, err := v.sceneJob(arg)
	if err != nil {
		return err
	}
	if fromArg != "" {
		if job.From, err = seconds(fromArg, "начало"); err != nil {
			return err
		}
	}
	if toArg != "" {
		if job.To, err = seconds(toArg, "конец"); err != nil {
			return err
		}
	}
	if !v.manual {
		job.Deadline = time.Now().Add(renderBudget)
	}
	st, err := v.studio()
	if err != nil {
		return err
	}
	defer func() { _ = st.Close(v.ctx) }()
	var res videoengine.Result
	if err := v.produce(t, func(p string) error {
		var rerr error
		res, rerr = st.Render(v.ctx, job, m.FFmpeg, p)
		return rerr
	}); err != nil {
		return sceneFailure(err)
	}
	s := res.Settings
	v.out("Видео без звука: %s — %.2f–%.2f с, %d×%d, %s к/с, %d кадров (нарисовано %d) за %.1f с.",
		t.shown, res.From, res.To, s.Width, s.Height, strconv.FormatFloat(s.FPS, 'f', -1, 64), res.Frames, res.Drawn, res.Elapsed.Seconds())
	if !res.Complete {
		end := s.Duration
		if job.To > 0 {
			end = job.To
		}
		v.out("ЧАСТЬ: время вызова кончилось на %.2f с из %.2f. Дорисуй остаток: video_render %s <новый.mp4> %.2f%s, затем склей части по порядку video_join.",
			res.To, end, arg, res.To, map[bool]string{true: " " + strconv.FormatFloat(job.To, 'f', 2, 64), false: ""}[job.To > 0])
	} else {
		v.out("Дальше: звук (video_voice, video_sound, video_mix), затем video_check и video_look … sheet.")
	}
	return nil
}

// voiceScript reads a narration: {"voice": "...", "lines": [...]}, a bare array of lines, or text with one line per line.
func voiceScript(data []byte, ext string) (lines []videoengine.Line, voice string, err error) {
	if ext == ".txt" || ext == ".md" {
		for l := range strings.SplitSeq(string(data), "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
				lines = append(lines, videoengine.Line{Text: l})
			}
		}
		return lines, "", nil
	}
	var obj struct {
		Voice string             `json:"voice"`
		Lines []videoengine.Line `json:"lines"`
	}
	if err := json.Unmarshal(data, &obj); err == nil && len(obj.Lines) > 0 {
		return obj.Lines, obj.Voice, nil
	}
	if err := json.Unmarshal(data, &lines); err != nil {
		return nil, "", refused("реплики — {\"voice\": \"ru-dmitri\", \"lines\": [{\"text\": \"…\", \"at\": 0.4}]}, массив таких строк или .txt по строке: %s", errText(err))
	}
	return lines, "", nil
}

func (v *videoRun) voice(script, output, voiceArg string) error {
	t, err := v.toolset()
	if err != nil {
		return err
	}
	ext := lowerExt(script)
	data, _, err := readSource(v.place, script, []string{".json", ".txt", ".md"}, maxScriptBytes)
	if err != nil {
		return err
	}
	lines, voice, err := voiceScript(data, ext)
	if err != nil {
		return err
	}
	if voiceArg != "" {
		voice = voiceArg
	}
	if voice == "" {
		voice = "ru"
		for _, l := range lines {
			if !hasCyrillic(l.Text) {
				voice = "en"
				break
			}
		}
	}
	tw, err := v.target(output, []string{".wav"})
	if err != nil {
		return err
	}
	defer tw.close()
	srtArg := strings.TrimSuffix(output, filepath.Ext(output)) + ".srt"
	ts, err := writeTarget(v.place, srtArg, ".srt")
	if err != nil {
		return err
	}
	defer ts.close()
	dir, err := v.scratch()
	if err != nil {
		return err
	}
	var spoken []videoengine.Spoken
	if err := v.produce(tw, func(p string) error {
		var serr error
		spoken, serr = t.Speak(v.ctx, lines, voice, dir, p)
		return serr
	}); err != nil {
		if errors.Is(err, videoengine.ErrTampered) || errors.Is(err, videoengine.ErrNotInstalled) {
			return refused("голос не готов: %s", errText(err))
		}
		return mediaFailure("озвучка", err)
	}
	if err := createNew(ts, []byte(videoengine.SRT(spoken, 42))); err != nil {
		return err
	}
	v.out("Озвучка: %s; субтитры: %s", tw.shown, ts.shown)
	for i, s := range spoken {
		wpm := 0.0
		if d := s.End - s.Start; d > 0 {
			wpm = float64(s.Words) / d * 60
		}
		v.out("%2d. %6.2f–%6.2f с (%4.2f с, %3.0f сл/мин, %s) %s", i+1, s.Start, s.End, s.End-s.Start, wpm, s.Voice, s.Text)
	}
	v.out("Голос синтетический: сообщи об этом там, где ролик публикуется.")
	return nil
}

func hasCyrillic(s string) bool {
	for _, r := range s {
		if r >= 0x400 && r <= 0x4ff {
			return true
		}
	}
	return false
}

func (v *videoRun) sound(kind, output, secArg string) error {
	m, _, err := v.media()
	if err != nil {
		return err
	}
	d := map[string]float64{"click": 0.08, "keys": 1.5, "pop": 0.25, "whoosh": 0.6, "ding": 1.6, "thud": 0.5, "bed": 30, "room": 10}[kind]
	if secArg != "" {
		if d, err = seconds(secArg, "длительность"); err != nil {
			return err
		}
	}
	if d <= 0 || d > 600 {
		if _, ok := videoengine.Sounds()[kind]; ok {
			return refused("длительность — от 0 до 600 секунд")
		}
	}
	t, err := v.target(output, []string{".wav"})
	if err != nil {
		return err
	}
	defer t.close()
	if err := v.produce(t, func(p string) error { return m.Sound(v.ctx, kind, d, p) }); err != nil {
		return refused("%s", oneLineText(err.Error()))
	}
	v.out("Звук %s (%s), %.2f с: %s", kind, videoengine.Sounds()[kind], d, t.shown)
	return nil
}

// mixPlan is the plan of video mix.
type mixPlan struct {
	Loudness     float64 `json:"loudness"`
	KeepOriginal bool    `json:"keepOriginal"`
	Tracks       []struct {
		File    string  `json:"file"`
		At      float64 `json:"at"`
		Gain    float64 `json:"gain"`
		Music   bool    `json:"music"`
		FadeIn  float64 `json:"fadeIn"`
		FadeOut float64 `json:"fadeOut"`
		Loop    bool    `json:"loop"`
		Trim    float64 `json:"trim"`
	} `json:"tracks"`
}

func (v *videoRun) mix(video, planArg, output string) error {
	m, _, err := v.media()
	if err != nil {
		return err
	}
	data, _, err := readSource(v.place, planArg, []string{".json"}, maxPlanBytes)
	if err != nil {
		return err
	}
	var plan mixPlan
	if err := json.Unmarshal(data, &plan); err != nil {
		return refused("план — JSON {\"loudness\": -14, \"tracks\": [{\"file\": \"voice.wav\", \"at\": 0, \"gain\": 0, \"music\": false}]}: %s", errText(err))
	}
	if plan.Loudness == 0 {
		plan.Loudness = -14
	}
	if plan.Loudness < -30 || plan.Loudness > -8 {
		return refused("громкость — от -30 до -8 LUFS, дано %v", plan.Loudness)
	}
	if len(plan.Tracks) == 0 && !plan.KeepOriginal {
		return refused("в плане нет дорожек")
	}
	if len(plan.Tracks) > 64 {
		return refused("не больше 64 дорожек")
	}
	t, err := v.target(output, []string{".mp4"})
	if err != nil {
		return err
	}
	defer t.close()
	vf, _, err := openSource(v.place, video, videoExts(), maxMediaBytes)
	if err != nil {
		return err
	}
	files := []*os.File{vf}
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()
	info, err := m.Probe(v.ctx, vf)
	if err != nil {
		return mediaFailure("видео не читается", err)
	}
	opened := map[string]int{}
	var tracks []videoengine.Track
	for i, tr := range plan.Tracks {
		if err := checkRelName(tr.File); err != nil {
			return refused("дорожка %d: %s", i+1, err)
		}
		idx, ok := opened[tr.File]
		if !ok {
			f, _, err := openSource(v.place, filepath.Join(filepath.Dir(planArg), filepath.FromSlash(tr.File)), append(audioExts(), videoExts()...), maxMediaBytes)
			if err != nil {
				return err
			}
			files = append(files, f)
			idx = len(files) - 1
			opened[tr.File] = idx
		}
		if tr.At < 0 || tr.At > info.Duration || math.Abs(tr.Gain) > 40 || tr.FadeIn < 0 || tr.FadeOut < 0 || tr.Trim < 0 {
			return refused("дорожка %d (%s): at в пределах ролика (0..%.2f), gain от -40 до 40 дБ, fadeIn, fadeOut и trim не отрицательны", i+1, tr.File, info.Duration)
		}
		tracks = append(tracks, videoengine.Track{Input: idx, At: tr.At, Gain: tr.Gain, Music: tr.Music, FadeIn: tr.FadeIn, FadeOut: tr.FadeOut, Loop: tr.Loop, Trim: tr.Trim})
	}
	if err := v.produce(t, func(p string) error {
		return m.Mix(v.ctx, files, info, tracks, plan.KeepOriginal, plan.Loudness, p)
	}); err != nil {
		return mediaFailure("сведение", err)
	}
	out, err := os.Open(filepath.Join(v.tmp, filepath.Base(lastScratch(v.tmp, ".mp4"))))
	if err == nil {
		defer func() { _ = out.Close() }()
		if l, err := m.Measure(v.ctx, out); err == nil {
			v.out("Громкость итога: %.1f LUFS, пик %.1f dBTP (цель %.0f LUFS).", l.Integrated, l.TruePeak, plan.Loudness)
		}
	}
	v.out("Сведено: %s — %.2f с, %d дорожек. Проверь: video_check и послушай начало и конец.", t.shown, info.Duration, len(tracks))
	return nil
}

func lastScratch(dir, ext string) string {
	entries, _ := os.ReadDir(dir)
	var last string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ext) && strings.HasPrefix(e.Name(), "out-") {
			last = e.Name()
		}
	}
	return last
}

func checkRelName(rel string) error {
	if rel == "" || filepath.IsAbs(rel) || strings.Contains(rel, "\\") {
		return errors.New("файл — путь от каталога плана с прямыми косыми")
	}
	for p := range strings.SplitSeq(rel, "/") {
		if p == "" || p == "." || p == ".." {
			return errors.New("в пути файла есть пустая часть или переход наверх")
		}
	}
	return nil
}

func (v *videoRun) openMedia(m videoengine.Media, arg string, exts []string) (*os.File, videoengine.Info, error) {
	f, _, err := openSource(v.place, arg, exts, maxMediaBytes)
	if err != nil {
		return nil, videoengine.Info{}, err
	}
	info, err := m.Probe(v.ctx, f)
	if err != nil {
		_ = f.Close()
		return nil, info, mediaFailure("файл не читается как видео или звук", err)
	}
	return f, info, nil
}

func (v *videoRun) probe(arg string) error {
	m, _, err := v.media()
	if err != nil {
		return err
	}
	f, info, err := v.openMedia(m, arg, append(videoExts(), audioExts()...))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	v.out("%s: %.2f с, %.1f МБ, %s", filepath.Base(arg), info.Duration, float64(info.Size)/(1<<20), info.Format)
	if info.HasVideo {
		v.out("Картинка: %s %s, %d×%d (%s), %.3f к/с", info.VideoCodec, info.PixFmt, info.Width, info.Height, aspect(info.Width, info.Height), info.FPS)
	}
	if info.HasAudio {
		v.out("Звук: %s, %d Гц, каналов %d", info.AudioCodec, info.SampleRate, info.Channels)
		if l, err := m.Measure(v.ctx, f); err == nil {
			v.out("Громкость: %.1f LUFS, диапазон %.1f LU, пик %.1f dBTP", l.Integrated, l.Range, l.TruePeak)
		}
	}
	return nil
}

func aspect(w, h int) string {
	if w == 0 || h == 0 {
		return "?"
	}
	r := float64(w) / float64(h)
	for _, a := range []struct {
		name string
		v    float64
	}{{"16:9", 16.0 / 9}, {"9:16", 9.0 / 16}, {"1:1", 1}, {"4:5", 0.8}, {"4:3", 4.0 / 3}, {"21:9", 21.0 / 9}} {
		if math.Abs(r-a.v) < 0.02 {
			return a.name
		}
	}
	return strconv.FormatFloat(r, 'f', 3, 64) + ":1"
}

// platform is what a platform asks of an uploaded film; the numbers are guides of their help pages, checked as warnings.
type platform struct {
	aspects []string
	// shown says the platform plays any other shape with bars, so another shape is a note and not a fault.
	shown     bool
	maxDur    float64
	minHeight int
	loudness  float64
}

func platforms() map[string]platform {
	return map[string]platform{
		"youtube":  {[]string{"16:9"}, true, 0, 720, -14},
		"shorts":   {[]string{"9:16", "1:1"}, false, 180, 1280, -14},
		"reels":    {[]string{"9:16", "4:5"}, false, 180, 1280, -14},
		"tiktok":   {[]string{"9:16"}, false, 600, 1280, -14},
		"telegram": {nil, false, 0, 0, -16},
		"x":        {[]string{"16:9", "1:1"}, true, 140, 720, -14},
	}
}

func (v *videoRun) check(arg, plat string) error {
	m, _, err := v.media()
	if err != nil {
		return err
	}
	f, info, err := v.openMedia(m, arg, videoExts())
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var p platform
	if plat != "" {
		var ok bool
		if p, ok = platforms()[strings.ToLower(plat)]; !ok {
			return refused("нет площадки %q; есть: youtube, shorts, reels, tiktok, telegram, x", plat)
		}
	}
	var problems, notes []string
	bad := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	note := func(format string, a ...any) { notes = append(notes, fmt.Sprintf(format, a...)) }
	if !info.HasVideo {
		bad("нет картинки")
	} else {
		if info.VideoCodec != "h264" {
			bad("кодек картинки %s, площадки ждут H.264", info.VideoCodec)
		}
		if info.PixFmt != "yuv420p" {
			bad("пиксели %s: нужен yuv420p, иначе часть плееров покажет чёрный экран", info.PixFmt)
		}
		if info.Width%2 != 0 || info.Height%2 != 0 {
			bad("нечётный размер %d×%d", info.Width, info.Height)
		}
		if a := aspect(info.Width, info.Height); len(p.aspects) > 0 && !slices.Contains(p.aspects, a) && p.shown {
			note("пропорции %s: %s покажет ролик с полосами; для полного экрана — video_fit %s", a, plat, p.aspects[0])
		} else if len(p.aspects) > 0 && !slices.Contains(p.aspects, a) {
			bad("пропорции %s, для %s — %s: video_fit", aspect(info.Width, info.Height), plat, strings.Join(p.aspects, " или "))
		}
		if p.minHeight > 0 && min(info.Width, info.Height) < min(p.minHeight, 720) {
			bad("размер %d×%d мал для %s", info.Width, info.Height, plat)
		}
	}
	if p.maxDur > 0 && info.Duration > p.maxDur {
		bad("%.1f с длиннее %.0f с, допустимых для %s", info.Duration, p.maxDur, plat)
	}
	target := p.loudness
	if target == 0 {
		target = -14
	}
	if !info.HasAudio {
		note("звука нет: если ролик немой намеренно — подпиши это в описании")
	} else {
		if info.AudioCodec != "aac" {
			bad("кодек звука %s, площадки ждут AAC", info.AudioCodec)
		}
		if l, err := m.Measure(v.ctx, f); err == nil {
			switch {
			case math.IsInf(l.Integrated, -1):
				bad("звук беззвучен")
			case math.Abs(l.Integrated-target) > 2:
				bad("громкость %.1f LUFS, цель около %.0f: свести заново через video_mix", l.Integrated, target)
			default:
				note("громкость %.1f LUFS — в норме", l.Integrated)
			}
			if l.TruePeak > -1 {
				bad("пик %.1f dBTP выше -1: возможны искажения после сжатия площадкой", l.TruePeak)
			}
		}
	}
	black, silent, err := m.Spans(v.ctx, f, info)
	if err == nil {
		for _, b := range black {
			if b[0] < 0.1 {
				bad("ролик начинается с чёрного (%.2f–%.2f с): первые секунды решают, досмотрят ли", b[0], b[1])
			} else {
				note("чёрный экран %.2f–%.2f с", b[0], b[1])
			}
		}
		for _, s := range silent {
			if s[0] < 0.1 && s[1] > 1.5 {
				bad("первые %.1f с — тишина", s[1])
			} else {
				note("тишина %.2f–%.2f с", s[0], s[1])
			}
		}
	}
	v.out("%s: %.2f с, %d×%d (%s), %.2f к/с", filepath.Base(arg), info.Duration, info.Width, info.Height, aspect(info.Width, info.Height), info.FPS)
	for _, s := range problems {
		v.out("ИСПРАВИТЬ: %s", s)
	}
	for _, s := range notes {
		v.out("заметка: %s", s)
	}
	if len(problems) == 0 {
		v.out("Технически готово. Посмотри сам: video_look %s sheet — и сверь с задачей.", arg)
	}
	return nil
}

func (v *videoRun) cut(arg, fromArg, toArg, output string) error {
	m, _, err := v.media()
	if err != nil {
		return err
	}
	from, err := seconds(fromArg, "начало")
	if err != nil {
		return err
	}
	to, err := seconds(toArg, "конец")
	if err != nil {
		return err
	}
	if to <= from {
		return refused("конец %.2f не позже начала %.2f", to, from)
	}
	t, err := v.target(output, []string{".mp4"})
	if err != nil {
		return err
	}
	defer t.close()
	f, info, err := v.openMedia(m, arg, videoExts())
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if from >= info.Duration {
		return refused("начало %.2f позже конца ролика (%.2f с)", from, info.Duration)
	}
	if err := v.produce(t, func(p string) error { return m.Cut(v.ctx, f, from, min(to, info.Duration), p) }); err != nil {
		return mediaFailure("вырезка", err)
	}
	v.out("Часть %.2f–%.2f с: %s", from, min(to, info.Duration), t.shown)
	return nil
}

func (v *videoRun) join(list, output, fadeArg string) error {
	m, _, err := v.media()
	if err != nil {
		return err
	}
	var names []string
	switch {
	case strings.HasPrefix(strings.TrimSpace(list), "["):
		if err := json.Unmarshal([]byte(list), &names); err != nil {
			return refused("список — JSON-массив путей: %s", errText(err))
		}
	case lowerExt(list) == ".json" || lowerExt(list) == ".txt":
		data, _, err := readSource(v.place, list, []string{".json", ".txt"}, maxPlanBytes)
		if err != nil {
			return err
		}
		if lowerExt(list) == ".json" {
			if err := json.Unmarshal(data, &names); err != nil {
				return refused("список — JSON-массив путей: %s", errText(err))
			}
		} else {
			for l := range strings.SplitSeq(string(data), "\n") {
				if l = strings.TrimSpace(l); l != "" {
					names = append(names, l)
				}
			}
		}
	default:
		return refused("список — [\"часть1.mp4\", \"часть2.mp4\"] или файл .json/.txt с путями")
	}
	if len(names) < 2 || len(names) > 50 {
		return refused("склеиваются от 2 до 50 файлов")
	}
	fade := 0.0
	if fadeArg != "" {
		if fade, err = seconds(fadeArg, "переход"); err != nil {
			return err
		}
	}
	t, err := v.target(output, []string{".mp4"})
	if err != nil {
		return err
	}
	defer t.close()
	var files []*os.File
	var infos []videoengine.Info
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()
	total := 0.0
	for _, n := range names {
		f, info, err := v.openMedia(m, n, videoExts())
		if err != nil {
			return err
		}
		files, infos = append(files, f), append(infos, info)
		total += info.Duration
	}
	if err := v.produce(t, func(p string) error { return m.Join(v.ctx, files, infos, fade, p) }); err != nil {
		return mediaFailure("склейка", err)
	}
	v.out("Склеено %d частей, около %.2f с, %d×%d: %s", len(names), total-fade*float64(len(names)-1), infos[0].Width, infos[0].Height, t.shown)
	return nil
}

func (v *videoRun) fit(arg, format, output, mode string) error {
	m, _, err := v.media()
	if err != nil {
		return err
	}
	fm, ok := videoengine.Formats()[format]
	if !ok {
		return refused("формат — 16:9, 9:16, 1:1, 4:5 или 720p, дано %q", format)
	}
	bg := "black"
	switch mode {
	case "", "pad":
		mode = "pad"
	case "crop", "bars":
	default:
		return refused("способ — pad (поверх размытой копии), crop (обрезать края) или bars (полосы), дано %q", mode)
	}
	t, err := v.target(output, []string{".mp4"})
	if err != nil {
		return err
	}
	defer t.close()
	f, info, err := v.openMedia(m, arg, videoExts())
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := v.produce(t, func(p string) error { return m.Fit(v.ctx, f, info, fm, mode, bg, p) }); err != nil {
		return mediaFailure("перекадровка", err)
	}
	v.out("%s (%d×%d, %s): %s. Проверь, что главное в кадре: video_look … sheet.", fm.Name, fm.Width, fm.Height, mode, t.shown)
	return nil
}

func (v *videoRun) captions(arg, subs, output, style string) error {
	m, _, err := v.media()
	if err != nil {
		return err
	}
	st := videoengine.CaptionsBottom
	switch style {
	case "", "bottom":
	case "short":
		st = videoengine.CaptionsShort
	default:
		return refused("стиль — bottom или short, дано %q", style)
	}
	data, _, err := readSource(v.place, subs, []string{".srt", ".ass"}, maxScriptBytes)
	if err != nil {
		return err
	}
	t, err := v.target(output, []string{".mp4"})
	if err != nil {
		return err
	}
	defer t.close()
	f, info, err := v.openMedia(m, arg, videoExts())
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	dir, err := v.scratch()
	if err != nil {
		return err
	}
	subPath := filepath.Join(dir, "captions"+lowerExt(subs))
	fonts := filepath.Join(dir, "fonts")
	if err := os.WriteFile(subPath, data, 0o600); err != nil { //nolint:gosec // subPath is a fixed name in the private scratch directory of this run
		return broken("субтитры не подготовлены: %s", errText(err))
	}
	if err := videoengine.WriteCaptionFonts(fonts); err != nil {
		return broken("шрифты субтитров не подготовлены: %s", errText(err))
	}
	if err := v.produce(t, func(p string) error { return m.Captions(v.ctx, f, info, subPath, fonts, st, p) }); err != nil {
		return mediaFailure("субтитры", err)
	}
	v.out("Субтитры вшиты (%s): %s. Проверь читаемость: video_look … 3 кадра с репликами.", st, t.shown)
	return nil
}
