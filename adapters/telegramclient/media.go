package telegramclient

import (
	"context"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// mediaDirOf returns the folder that holds downloaded media under the host state directory.
func mediaDirOf(stateDir string) string {
	return filepath.Join(stateDir, "telegram", "media")
}

// mediaOf returns the file location, the size and the file extension of the media of a message.
func mediaOf(media tg.MessageMediaClass) (loc tg.InputFileLocationClass, size int64, ext string, err error) {
	switch m := media.(type) {
	case *tg.MessageMediaPhoto:
		p, ok := m.Photo.(*tg.Photo)
		if !ok {
			break
		}
		typ, n := largestPhoto(p.Sizes)
		return &tg.InputPhotoFileLocation{
			ID: p.ID, AccessHash: p.AccessHash, FileReference: p.FileReference,
			ThumbSize: typ,
		}, n, ".jpg", nil
	case *tg.MessageMediaDocument:
		d, ok := m.Document.(*tg.Document)
		if !ok {
			break
		}
		return &tg.InputDocumentFileLocation{ID: d.ID, AccessHash: d.AccessHash, FileReference: d.FileReference},
			d.Size, documentExt(d), nil
	}
	return nil, 0, "", orchestration.ErrTelegramNoMedia
}

// largestPhoto returns the type and the size of the largest downloadable size of a photo.
func largestPhoto(sizes []tg.PhotoSizeClass) (typ string, size int64) {
	var bestSize int64 = -1
	for _, s := range sizes {
		var t string
		var n int64
		switch v := s.(type) {
		case *tg.PhotoSize:
			t, n = v.Type, int64(v.Size)
		case *tg.PhotoSizeProgressive:
			t = v.Type
			if len(v.Sizes) > 0 {
				n = int64(v.Sizes[len(v.Sizes)-1])
			}
		default:
			continue
		}
		if n > bestSize {
			typ, bestSize = t, n
		}
	}
	return typ, max(bestSize, 0)
}

// documentExt returns the extension of a document: its file name first, then its MIME type.
func documentExt(d *tg.Document) string {
	for _, a := range d.Attributes {
		if f, ok := a.(*tg.DocumentAttributeFilename); ok {
			if e := cleanExt(filepath.Ext(f.FileName)); e != "" {
				return e
			}
		}
	}
	if exts, err := mime.ExtensionsByType(d.MimeType); err == nil && len(exts) > 0 {
		if e := cleanExt(exts[0]); e != "" {
			return e
		}
	}
	return ".bin"
}

// cleanExt keeps an extension made of lower-case letters and digits; anything else yields "".
func cleanExt(ext string) string {
	ext = strings.ToLower(ext)
	if len(ext) < 2 || len(ext) > 10 || ext[0] != '.' {
		return ""
	}
	for i := 1; i < len(ext); i++ {
		c := ext[i]
		if !isLowerOrDigit(c) {
			return ""
		}
	}
	return ext
}

// safeSegment turns a canonical reference into a file name part: letters, digits, '-' and '_' stay.
func safeSegment(s string) string {
	b := []byte(s)
	for i, c := range b {
		if !isSegmentByte(c) {
			b[i] = '_'
		}
	}
	return string(b)
}

// isLowerOrDigit reports whether c is an ASCII lower-case letter or digit.
func isLowerOrDigit(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
}

// isSegmentByte reports whether c may stay in a file name part.
func isSegmentByte(c byte) bool {
	return isLowerOrDigit(c) || c >= 'A' && c <= 'Z' || c == '-' || c == '_'
}

// fetchMessage returns one message of a chat by id.
func (cn *conn) fetchMessage(ctx context.Context, in tg.InputPeerClass, msgID int) (*tg.Message, error) {
	res, err := cn.api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: in, OffsetID: msgID + 1, Limit: 1})
	if err != nil {
		return nil, mapRPCError(err)
	}
	msgs, _, _ := unpackMessages(res)
	for _, m := range msgs {
		if v, ok := m.(*tg.Message); ok && v.ID == msgID {
			return v, nil
		}
	}
	return nil, orchestration.ErrTelegramMessageNotFound
}

// downloadMedia saves the media of a message under mediaDir and returns the path. The file is written
// under a ".part" name and renamed when complete; a file over the cap is removed.
func (cn *conn) downloadMedia(ctx context.Context, mediaDir, peerRef string, msgID int) (string, error) {
	if msgID <= 0 {
		return "", errInvalid("message id")
	}
	in, peer, err := cn.resolve(ctx, peerRef)
	if err != nil {
		return "", err
	}
	msg, err := cn.fetchMessage(ctx, in, msgID)
	if err != nil {
		return "", err
	}
	loc, size, ext, err := mediaOf(msg.Media)
	if err != nil {
		return "", err
	}
	if size > cn.maxDownload {
		return "", fmt.Errorf("%w: %d bytes", orchestration.ErrTelegramTooLarge, size)
	}
	dir := filepath.Join(mediaDir, safeSegment(peer.Ref))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	final := filepath.Join(dir, strconv.Itoa(msgID)+ext)
	part := final + ".part"
	_ = os.Remove(part) // a planted link under the part name is removed, not written through
	if _, err := downloader.NewDownloader().Download(cn.api, loc).ToPath(ctx, part); err != nil {
		_ = os.Remove(part)
		return "", mapRPCError(err)
	}
	info, err := os.Lstat(part)
	if err != nil {
		return "", err
	}
	if info.Size() > cn.maxDownload {
		_ = os.Remove(part)
		return "", fmt.Errorf("%w: %d bytes", orchestration.ErrTelegramTooLarge, info.Size())
	}
	if err := os.Rename(part, final); err != nil {
		_ = os.Remove(part)
		return "", err
	}
	return final, nil
}

// uploadFile uploads a local regular file for sending. A photo is sent as a photo only for jpg and png;
// everything else goes as a document with its file name.
func (cn *conn) uploadFile(ctx context.Context, path string) (tg.InputMediaClass, error) {
	file, err := uploader.NewUploader(cn.api).FromPath(ctx, path)
	if err != nil {
		return nil, mapRPCError(err)
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".jpg" || ext == ".jpeg" || ext == ".png" {
		return &tg.InputMediaUploadedPhoto{File: file}, nil
	}
	mimeType := mime.TypeByExtension(ext)
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	return &tg.InputMediaUploadedDocument{
		File:       file,
		MimeType:   mimeType,
		Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: filepath.Base(path)}},
	}, nil
}
