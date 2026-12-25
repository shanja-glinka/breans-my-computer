// Package imagegeneration makes bounded requests to an image provider.
package imagegeneration

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

const providerEndpoint = "https://api.openai.com/v1/images/generations"

// OpenAI generates a JPEG through the OpenAI Images API.
type OpenAI struct {
	client   *http.Client
	endpoint string
	apiKey   string
}

// NewOpenAI builds an Images API adapter whose credentials stay in the service.
func NewOpenAI(apiKey string) *OpenAI {
	return &OpenAI{
		client: &http.Client{
			Timeout: 95 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		endpoint: providerEndpoint,
		apiKey:   apiKey,
	}
}

// Generate requests one low-quality JPEG and reads only bounded inline image data.
func (g *OpenAI) Generate(ctx context.Context, prompt string, maxBytes int) ([]byte, error) {
	if g.apiKey == "" || prompt == "" || maxBytes <= 0 {
		return nil, errors.New("image generation unavailable")
	}
	body, err := json.Marshal(map[string]any{
		"model": "gpt-image-2.6-flare", "prompt": prompt, "n": 1,
		"quality": "low", "size": "1024x1024", "output_format": "jpeg", "output_compression": 75,
	})
	if err != nil {
		return nil, errors.New("image request could not be encoded")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("image request could not be built")
	}
	req.Header.Set("Authorization", "Bearer "+g.apiKey)
	req.Header.Set("Content-Type", "application/json")
	res, err := g.client.Do(req)
	if err != nil {
		return nil, errors.New("image provider did not respond")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, errors.New("image provider refused the request")
	}
	encodedLimit := base64.StdEncoding.EncodedLen(maxBytes)
	const metadataLimit = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(res.Body, int64(encodedLimit+metadataLimit+1)))
	if err != nil || len(raw) > encodedLimit+metadataLimit {
		return nil, errors.New("image provider response is over its bound or incomplete")
	}
	var response struct {
		Data []struct {
			Bytes string `json:"b64_json"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &response) != nil || len(response.Data) != 1 || len(response.Data[0].Bytes) > encodedLimit {
		return nil, errors.New("image provider response has no usable image")
	}
	image, err := base64.StdEncoding.Strict().DecodeString(response.Data[0].Bytes)
	if err != nil || len(image) == 0 || len(image) > maxBytes {
		return nil, errors.New("image provider returned invalid image data")
	}
	return image, nil
}
