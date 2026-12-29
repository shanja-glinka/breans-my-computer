package hostworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/media"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

type loopAttachmentFetchFunc func(context.Context, string, int64) ([]byte, error)

func (f loopAttachmentFetchFunc) Fetch(ctx context.Context, locator string, limit int64) ([]byte, error) {
	return f(ctx, locator, limit)
}

func loopTestPNG(t *testing.T) []byte {
	t.Helper()
	pixels := image.NewGray(image.Rect(0, 0, 16, 16))
	for i := range pixels.Pix {
		pixels.Pix[i] = byte(i * i)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, pixels); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestLoopStagesTheSampledVideoAsAnImageUnderInputBudget(t *testing.T) {
	t.Parallel()
	var frame bytes.Buffer
	if err := jpeg.Encode(&frame, image.NewGray(image.Rect(0, 0, 16, 16)), nil); err != nil {
		t.Fatal(err)
	}
	var fetched atomic.Int64
	fetch := loopAttachmentFetchFunc(func(_ context.Context, locator string, maxBytes int64) ([]byte, error) {
		fetched.Add(1)
		if locator != "video-artifact" || maxBytes < int64(frame.Len()) || maxBytes > 8192*3/4 {
			t.Errorf("unexpected live video request: %q, limit %d", locator, maxBytes)
		}
		return frame.Bytes(), nil
	})
	f := newLoopFixture(t, "", 0, nil, fetch)
	input := loopArgs("s1", "c1", 1, "d1")
	input.MaxInputBytes = 8192
	input.Input.Attachments = []loopv1.Attachment{{
		MediaID: "video", MessageID: "message", Name: "clip.mp4", Kind: "document", MIME: media.MIMEMP4,
		Status: "partial", Reason: "выборочные неподвижные кадры", FetchURL: "video-artifact",
	}}
	f.send(t, input)
	eventually(t, "input delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	started := f.launcher.last().input("c1")
	if fetched.Load() != 1 || len(started.Images) != 1 || filepath.Ext(started.Images[0]) != ".jpg" ||
		!strings.Contains(started.Text, "выборочные неподвижные кадры") {
		t.Fatalf("the video derivative was not staged and marked partial: images=%v text=%q", started.Images, started.Text)
	}
	if data, err := os.ReadFile(started.Images[0]); err != nil || !bytes.Equal(data, frame.Bytes()) {
		t.Fatalf("unexpected staged image bytes: len=%d, %v", len(data), err)
	}
	_, _, _, dir := f.loops.prepareLoopAttachments(t.Context(), "s1", input.Input.Attachments, 600)
	if fetched.Load() != 1 || dir != "" {
		t.Fatal("a video was fetched even though the input budget could not carry its preview")
	}
}

func TestLoopPassesImagesToStartedAndSteeredInputsAndRemovesThemAtTurnEnd(t *testing.T) {
	t.Parallel()
	imageBytes := loopTestPNG(t)
	fetch := loopAttachmentFetchFunc(func(_ context.Context, locator string, maxBytes int64) ([]byte, error) {
		switch locator {
		case "image":
			if maxBytes != attachment.MaxImageBytes {
				t.Errorf("image limit = %d", maxBytes)
			}
			return imageBytes, nil
		case "document":
			return []byte("extracted document text"), nil
		case "bad-mime":
			return []byte("plain bytes posing as a PNG"), nil
		case "truncated":
			return imageBytes[:33], nil
		default:
			return nil, errors.New("private transport detail")
		}
	})
	f := newLoopFixture(t, "", 0, nil, fetch)
	input := loopArgs("s1", "c1", 1, "d1")
	input.MaxInputBytes = 1 << 16
	photo := loopv1.Attachment{MediaID: "image", MessageID: "message", Name: "photo.png", MIME: "image/png", Kind: "image", Status: "full", FetchURL: "image"}
	input.Input.Attachments = []loopv1.Attachment{
		photo,
		{MediaID: "document", MessageID: "message", Name: "report.txt", Kind: "document", Status: "partial", Reason: "limit", FetchURL: "document"},
		{MediaID: "missing", MessageID: "message", Name: "missing.png", MIME: "image/png", Kind: "image", Status: "full", FetchURL: "missing"},
		{MediaID: "bad-mime", MessageID: "message", Name: "bad.png", MIME: "image/png", Kind: "image", Status: "full", FetchURL: "bad-mime"},
		{MediaID: "truncated", MessageID: "message", Name: "truncated.png", MIME: "image/png", Kind: "image", Status: "full", FetchURL: "truncated"},
	}
	f.send(t, input)
	eventually(t, "input delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	started := srv.input("c1")
	if !strings.Contains(started.Text, "### report.txt\nextracted document text") ||
		!strings.Contains(started.Text, "missing.png» (сообщение message): содержимое не передано") ||
		!strings.Contains(started.Text, "bad.png» (сообщение message): содержимое не передано") ||
		!strings.Contains(started.Text, "truncated.png» (сообщение message): содержимое не передано — файл не удалось прочитать: не удалось декодировать изображение") ||
		strings.Contains(started.Text, "private transport detail") {
		t.Fatalf("attachment text: %q", started.Text)
	}
	steer := loopArgs("s1", "c2", 2, "d1")
	steer.MaxInputBytes = 1 << 16
	steer.Input.Attachments = []loopv1.Attachment{photo}
	f.send(t, steer)
	eventually(t, "input steered", func() bool { return f.status("c2") == loopv1.StatusSteered })
	steered := srv.input("c2")
	if len(started.Images) != 1 || len(steered.Images) != 1 || started.Images[0] == steered.Images[0] {
		t.Fatalf("images of started and steered inputs: %v, %v", started.Images, steered.Images)
	}
	paths := []string{started.Images[0], steered.Images[0]}
	for _, path := range paths {
		dir := filepath.Dir(path)
		if filepath.Dir(dir) != f.loops.workDir("s1") || filepath.Ext(path) != ".png" {
			t.Fatalf("image not under the session work directory: %q", path)
		}
		b, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(b, imageBytes) {
			t.Fatalf("image read: %q, %v", b, err)
		}
		for name, mode := range map[string]os.FileMode{dir: 0o700, path: 0o600} {
			info, err := os.Stat(name)
			if err != nil || info.Mode().Perm() != mode {
				t.Fatalf("permissions for %q: %v, %v", name, info, err)
			}
		}
	}
	srv.finish("thread-1", "")
	eventually(t, "both inputs done", func() bool { return f.status("c1") == loopv1.StatusDone && f.status("c2") == loopv1.StatusDone })
	for _, path := range paths {
		if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("attachment directory still exists: %q, %v", path, err)
		}
	}
}

func TestLoopChargesRenderedTextDocumentsAndEncodedImagesForStartAndSteer(t *testing.T) {
	t.Parallel()
	rawImage := loopTestPNG(t)
	largeDoc := strings.Repeat("large document text ", 200)
	const smallDoc = "small doc body"
	fetch := loopAttachmentFetchFunc(func(_ context.Context, locator string, _ int64) ([]byte, error) {
		switch locator {
		case "image":
			return rawImage, nil
		case "large":
			return []byte(largeDoc), nil
		case "small":
			return []byte(smallDoc), nil
		default:
			return nil, errors.New("unexpected fixture locator")
		}
	})
	f := newLoopFixture(t, "", 0, nil, fetch)
	photo := loopv1.Attachment{MediaID: "image", MessageID: "message", Name: "photo.png", MIME: "image/png", Kind: "image", Status: "full", FetchURL: "image"}
	document := loopv1.Attachment{MediaID: "large", MessageID: "message", Name: "large.txt", Kind: "document", Status: "full", FetchURL: "large"}
	start := loopArgs("s1", "c1", 1, "d1")
	start.Input.Bootstrap = strings.Repeat("bootstrap text ", 400)
	start.Input.Attachments = []loopv1.Attachment{document, photo}
	start.MaxInputBytes = int64(len(start.Input.Bootstrap) + len(start.Input.Text) + 700)
	f.send(t, start)
	eventually(t, "input delivered under the byte bound", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	first := srv.input("c1")
	if len(first.Images) != 1 || strings.Contains(first.Text, "large document text") ||
		!strings.Contains(first.Text, "large.txt» (сообщение message): содержимое не передано") {
		t.Fatalf("start staged %d images or ignored the document budget", len(first.Images))
	}

	steer := loopArgs("s1", "c2", 2, "d1")
	steer.Input.CatchUp = strings.Repeat("catch-up text ", 100)
	document.MediaID, document.FetchURL, document.Name = "small", "small", "small.txt"
	steer.Input.Attachments = []loopv1.Attachment{photo, document}
	imageNote := describeAttachment(ports.Attachment{Name: photo.Name, MessageID: photo.MessageID, Kind: photo.Kind, Status: photo.Status})
	docNote := describeAttachment(ports.Attachment{Name: document.Name, MessageID: document.MessageID, Kind: document.Kind, Status: document.Status})
	// Once the document has been staged and the rendered input deducted, raw image bytes fit but base64 does not.
	steer.MaxInputBytes = int64(len(steer.Input.CatchUp) + 2 + len(steer.Input.Text) + 4 +
		len(docNote) + len(document.Name) + len(smallDoc) + len("\n\n### \n") +
		len(imageNote) + len(photo.Name) + len(rawImage))
	f.send(t, steer)
	eventually(t, "input steered under the byte bound", func() bool { return f.status("c2") == loopv1.StatusSteered })
	second := srv.input("c2")
	if len(second.Images) != 0 || !strings.Contains(second.Text, "### small.txt\n"+smallDoc) ||
		!strings.Contains(second.Text, "photo.png» (сообщение message): содержимое не передано") {
		t.Fatalf("steer staged %d images or ignored the encoded-image budget: %q",
			len(second.Images), strings.TrimPrefix(second.Text, steer.Input.CatchUp))
	}
}

func TestLoopWithZeroInputByteBoundGivesAttachmentStatusesWithoutFetching(t *testing.T) {
	t.Parallel()
	fetch := loopAttachmentFetchFunc(func(_ context.Context, locator string, _ int64) ([]byte, error) {
		t.Errorf("zero-budget input fetched %q", locator)
		return nil, errors.New("unexpected fetch")
	})
	f := newLoopFixture(t, "", 0, nil, fetch)
	in := loopArgs("s1", "c1", 1, "d1")
	in.Input.Attachments = []loopv1.Attachment{
		{MediaID: "image", MessageID: "message", Name: "photo.png", MIME: "image/png", Kind: "image", Status: "full", FetchURL: "image"},
		{MediaID: "document", MessageID: "message", Name: "report.txt", Kind: "document", Status: "partial", FetchURL: "document"},
	}
	f.send(t, in)
	eventually(t, "zero-budget input delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	got := f.launcher.last().input("c1")
	if len(got.Images) != 0 || !strings.Contains(got.Text, in.Input.Text) ||
		!strings.Contains(got.Text, "photo.png» (сообщение message): содержимое не передано") ||
		!strings.Contains(got.Text, "report.txt» (сообщение message): содержимое не передано") {
		t.Fatalf("zero-budget content: %+v", got)
	}
	entries, err := os.ReadDir(f.loops.workDir("s1"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("zero-budget staging directory entries: %v, %v", entries, err)
	}
}

func TestLoopAttachmentCleanupSweepsOrphansAndRetriesAFailedRemoval(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	l := NewAssistantLoops(AssistantLoopsConfig{Root: t.TempDir()})
	failed := filepath.Join(l.workDir("orphaned"), loopAttachmentDirPrefix+"111")
	corrupt := filepath.Join(l.workDir("corrupt"), loopAttachmentDirPrefix+"222")
	keep := filepath.Join(l.workDir("corrupt"), loopAttachmentDirPrefix+"notes")
	for _, path := range []string{failed, corrupt, keep, l.stateDir()} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(l.stateDir(), "corrupt.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var release atomic.Bool
	l.removeStagedDir = func(path string) error {
		if path == failed && !release.Load() {
			return os.ErrPermission
		}
		return os.RemoveAll(path)
	}
	t.Cleanup(func() { cancel(); _ = l.Close() })
	if err := l.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(corrupt); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupt session's files were kept: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("unrelated directory removed: %v", err)
	}
	l.mu.Lock()
	_, tracked := l.attachmentRemovals[failed]
	l.mu.Unlock()
	if !tracked {
		t.Fatal("failed removal lost ownership")
	}
	release.Store(true)
	eventually(t, "orphan removal retried", func() bool {
		_, err := os.Stat(failed)
		return errors.Is(err, os.ErrNotExist)
	})
}

func TestLoopImageDecodingChecksAllGIFFramesWithinThePixelLimit(t *testing.T) {
	t.Parallel()
	frame := image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.Black, color.White})
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{frame, frame}, Delay: []int{1, 1}}); err != nil {
		t.Fatal(err)
	}
	good := buf.Bytes()
	if !decodesLoopImage(good, "image/gif") || decodesLoopImage(good[:len(good)-2], "image/gif") {
		t.Fatal("complete GIF and truncated last frame were not distinguished")
	}
	large := bytes.Clone(good)
	frameOffset := bytes.IndexByte(large, 0x2c)
	if frameOffset < 0 {
		t.Fatal("encoded GIF contained no image descriptor")
	}
	copy(large[frameOffset+5:frameOffset+9], []byte{0xff, 0xff, 0xff, 0xff})
	if loopGIFFramesFit(large) || decodesLoopImage(large, "image/gif") {
		t.Fatal("oversized frame inside a small GIF canvas was accepted")
	}
}

// shareAsLauncher stands in for the launcher's share of a session tree: the directories it walks get the group's read and search bits,
// and the files the group's read bit (isolation.Share, IMPL-083 F01).
func shareAsLauncher(dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Chmod(path, info.Mode().Perm()|0o050)
		}
		return os.Chmod(path, info.Mode().Perm()|0o040)
	})
}

// countStagedFiles counts the files under dir at the moment of the call.
func countStagedFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	if err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			n++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// A system host shares the thread directory after the staged image exists, so the agent group reads the image the unit is given: the
// share runs after the directory is made and again after the file is written (IMPL-083 F01).
func TestSystemStagedImagesAreSharedOnceTheFileExists(t *testing.T) {
	t.Parallel()
	encoded := loopTestPNG(t)
	root := t.TempDir()
	var shared []string
	var filesAtShare []int
	l := NewAssistantLoops(AssistantLoopsConfig{
		Root:    root,
		WorkDir: func(principal, key string) string { return filepath.Join(root, "trees", principal, "loop-cwd", key) },
		PrepareWorkDir: func(dir string) error {
			shared = append(shared, dir)
			filesAtShare = append(filesAtShare, countStagedFiles(t, dir))
			return shareAsLauncher(dir)
		},
		Fetcher: loopAttachmentFetchFunc(func(context.Context, string, int64) ([]byte, error) { return encoded, nil }),
	})
	l.principals.Store("s1", "principal-A")
	thread := l.workDir("s1")
	if err := os.MkdirAll(thread, 0o700); err != nil {
		t.Fatal(err)
	}
	files := []loopv1.Attachment{{MediaID: "image", MessageID: "message", Name: "photo.png", MIME: "image/png", Kind: "image", Status: "full", FetchURL: "image"}}
	images, _, _, _ := l.prepareLoopAttachments(t.Context(), "s1", files, 1<<20)
	if len(images) != 1 {
		t.Fatalf("images = %v", images)
	}
	if len(shared) != 2 {
		t.Fatalf("shares = %v, want one after the directory and one after the file", shared)
	}
	for _, dir := range shared {
		if dir != thread {
			t.Fatalf("shared %s, want the thread directory %s", dir, thread)
		}
	}
	if filesAtShare[0] != 0 || filesAtShare[1] != 1 {
		t.Fatalf("staged files at the shares = %v, want none before the image and the image at the second share", filesAtShare)
	}
	info, err := os.Stat(images[0])
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o040 == 0 {
		t.Fatalf("staged image mode %v: the agent group cannot read it", info.Mode())
	}
}

// A personal computer keeps its staged files as before: no share, the directory 0700 and the image 0600 (IMPL-083 F01).
func TestPersonalStagedImagesKeepTheirModes(t *testing.T) {
	t.Parallel()
	encoded := loopTestPNG(t)
	l := NewAssistantLoops(AssistantLoopsConfig{
		Root:    t.TempDir(),
		Fetcher: loopAttachmentFetchFunc(func(context.Context, string, int64) ([]byte, error) { return encoded, nil }),
	})
	if err := os.MkdirAll(l.workDir("s1"), 0o700); err != nil {
		t.Fatal(err)
	}
	files := []loopv1.Attachment{{MediaID: "image", MessageID: "message", Name: "photo.png", MIME: "image/png", Kind: "image", Status: "full", FetchURL: "image"}}
	images, _, _, dir := l.prepareLoopAttachments(t.Context(), "s1", files, 1<<20)
	if len(images) != 1 {
		t.Fatalf("images = %v", images)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("staged directory mode %v, want 0700", dirInfo.Mode())
	}
	imageInfo, err := os.Stat(images[0])
	if err != nil {
		t.Fatal(err)
	}
	if imageInfo.Mode().Perm() != 0o600 {
		t.Fatalf("staged image mode %v, want 0600", imageInfo.Mode())
	}
}

// A system host whose share of the staged directory is refused gives the unit no image: the attachment is unreadable instead (IMPL-083 F01).
func TestSystemStagingRefusedByTheShareGivesNoImage(t *testing.T) {
	t.Parallel()
	encoded := loopTestPNG(t)
	root := t.TempDir()
	l := NewAssistantLoops(AssistantLoopsConfig{
		Root:           root,
		WorkDir:        func(principal, key string) string { return filepath.Join(root, "trees", principal, "loop-cwd", key) },
		PrepareWorkDir: func(string) error { return errors.New("share refused") },
		Fetcher:        loopAttachmentFetchFunc(func(context.Context, string, int64) ([]byte, error) { return encoded, nil }),
	})
	l.principals.Store("s1", "principal-A")
	if err := os.MkdirAll(l.workDir("s1"), 0o700); err != nil {
		t.Fatal(err)
	}
	files := []loopv1.Attachment{{MediaID: "image", MessageID: "message", Name: "photo.png", MIME: "image/png", Kind: "image", Status: "full", FetchURL: "image"}}
	if images, _, _, _ := l.prepareLoopAttachments(t.Context(), "s1", files, 1<<20); len(images) != 0 {
		t.Fatalf("images %v reach the unit though their directory is not shared", images)
	}
}

// At a restart the staged directories of a system host's threads are swept under the principal the session record names, and only
// those: a directory of the thread that is not a staged one stays (IMPL-083 F01).
func TestSystemRestartSweepsStagedAttachmentsOfRecordedSessions(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	l := NewAssistantLoops(AssistantLoopsConfig{
		Root:    root,
		WorkDir: func(principal, key string) string { return filepath.Join(root, "trees", principal, "loop-cwd", key) },
	})
	if err := os.MkdirAll(l.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	record := func(key, principal string) {
		t.Helper()
		raw, err := json.Marshal(loopState{Key: key, Principal: principal})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(l.stateDir(), key+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	record("s1", "principal-A")
	record("s2", "principal-B")
	staged := func(principal, key string) string {
		t.Helper()
		path := filepath.Join(l.threadDir(principal, key), loopAttachmentDirPrefix+"111")
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	stagedA, stagedB := staged("principal-A", "s1"), staged("principal-B", "s2")
	notes := filepath.Join(l.threadDir("principal-A", "s1"), loopAttachmentDirPrefix+"notes")
	if err := os.MkdirAll(notes, 0o700); err != nil {
		t.Fatal(err)
	}
	l.clearRestartedLoopAttachments()
	for _, gone := range []string{stagedA, stagedB} {
		if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("staged directory %s was kept: %v", gone, err)
		}
	}
	if _, err := os.Stat(notes); err != nil {
		t.Fatalf("a directory that is not staged was removed: %v", err)
	}
}

func TestVoiceIsIndependentOfImageBudgetAndUsesAudioDeadline(t *testing.T) {
	wav := make([]byte, loopAudioBytes)
	copy(wav, "RIFF")
	copy(wav[8:], "WAVE")
	fetch := loopAttachmentFetchFunc(func(ctx context.Context, url string, limit int64) ([]byte, error) {
		end, ok := ctx.Deadline()
		if !ok || time.Until(end) < 25*time.Second || time.Until(end) > 30*time.Second || url != "audio" || limit != loopAudioBytes {
			t.Errorf("audio request: %s %d %v", url, limit, end)
		}
		return wav, nil
	})
	f := newLoopFixture(t, "", 0, nil, fetch)
	in := loopArgs("s1", "c1", 1, "d1")
	in.MaxInputBytes = 8192
	in.Input.Attachments = []loopv1.Attachment{{MediaID: "file", MessageID: "message", Name: "voice.wav", Kind: "audio", MIME: media.MIMEWAV, Status: "partial", FetchURL: "audio", Own: true}}
	if foreignInputHere(in.Input) {
		t.Fatal("the owner's recording became foreign")
	}
	f.send(t, in)
	eventually(t, "voice delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	sent := f.launcher.last().input("c1")
	if data, err := os.ReadFile(sent.Audio); err != nil || !bytes.Equal(data, wav) || len(sent.Images) != 0 {
		t.Fatalf("staged audio: %d bytes, %v", len(data), err)
	}
	in.Input.Attachments[0].Own = false
	if !foreignInputHere(in.Input) {
		t.Fatal("untrusted audio became an instruction")
	}
	for _, v := range []struct {
		name, version string
		want          bool
	}{{"codex", "0.179.9", false}, {"codex", "0.180.0", true}, {"codex", "0.181.0", true}, {"claude", "2.1.1", false}, {"codex", "", false}} {
		if audioInputSupported(v.name, v.version) != v.want {
			t.Errorf("wrong capability: %+v", v)
		}
	}
}
