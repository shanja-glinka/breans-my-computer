package roletoolrun

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
)

func TestDecodePNGEnvelopeAcceptsSyntheticPNG(t *testing.T) {
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(struct {
		MIMEType string `json:"mimeType"`
		Data     string `json:"data"`
	}{"image/png", base64.StdEncoding.EncodeToString(imageBytes.Bytes())})
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodePNGEnvelope(string(raw))
	if err != nil || !bytes.Equal(got, imageBytes.Bytes()) {
		t.Fatalf("decoded image = %d bytes, error %v", len(got), err)
	}
}

func TestDecodePNGEnvelopeRejectsMalformedOrOversizeResult(t *testing.T) {
	validPNG := syntheticPNGBytes(t, 2, 2)
	validData := base64.StdEncoding.EncodeToString(validPNG)
	oversizeBase64 := strings.Repeat("A", base64.StdEncoding.EncodedLen(int(attachment.MaxImageBytes)+1))
	tests := map[string]string{
		"empty":               "",
		"not an object":       `[]`,
		"non PNG bytes":       `{"mimeType":"image/png","data":"` + base64.StdEncoding.EncodeToString([]byte("not a png")) + `"}`,
		"wrong MIME":          `{"mimeType":"image/jpeg","data":"` + validData + `"}`,
		"unknown field":       `{"mimeType":"image/png","data":"` + validData + `","path":"/tmp/secret"}`,
		"duplicate key":       `{"mimeType":"image/png","data":"` + validData + `","data":"` + validData + `"}`,
		"trailing token":      `{"mimeType":"image/png","data":"` + validData + `"}{}`,
		"noncanonical base64": `{"mimeType":"image/png","data":"` + validData + `\n"}`,
		"decoded size":        `{"mimeType":"image/png","data":"` + oversizeBase64 + `"}`,
		"pixel bound":         `{"mimeType":"image/png","data":"` + base64.StdEncoding.EncodeToString(pngHeaderOnly(t, 4097, 4097)) + `"}`,
	}
	for name, raw := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := decodePNGEnvelope(raw); err == nil {
				t.Fatal("invalid image result was accepted")
			}
		})
	}
	if _, err := decodePNGEnvelope(strings.Repeat(" ", 8<<20+1)); err == nil {
		t.Fatal("oversize envelope was accepted")
	}
}

func syntheticPNGBytes(t *testing.T, width, height int) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := png.Encode(&out, image.NewRGBA(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func pngHeaderOnly(t *testing.T, width, height uint32) []byte {
	t.Helper()
	var out bytes.Buffer
	out.Write([]byte("\x89PNG\r\n\x1a\n"))
	chunk := make([]byte, 4+4+13)
	binary.BigEndian.PutUint32(chunk[:4], 13)
	copy(chunk[4:8], "IHDR")
	binary.BigEndian.PutUint32(chunk[8:12], width)
	binary.BigEndian.PutUint32(chunk[12:16], height)
	chunk[16], chunk[17] = 8, 6
	out.Write(chunk)
	crc := crc32.ChecksumIEEE(chunk[4:])
	if err := binary.Write(&out, binary.BigEndian, crc); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
