package codexcatalogfile

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
)

//go:embed models-rust-v0.161.0.json
var bundled string

func bundledData(model string) ([]byte, error) {
	data := []byte(bundled)
	digest := sha256.Sum256(data)
	if model != models.Role(models.BundledCatalog, "codex").ID || len(data) != 423188 || hex.EncodeToString(digest[:]) != "a70fb24ef5853aec885c5db329b9b80d4dc8a6cd70dad74490cb184f2067705f" {
		return nil, errors.New("bundled Codex catalog identity differs")
	}
	if err := validate(data, model); err != nil {
		return nil, err
	}
	var catalog struct {
		Models []modelInfo `json:"models"`
	}
	if err := json.Unmarshal(data, &catalog); err != nil || len(catalog.Models) != 10 {
		return nil, errors.New("bundled Codex model count differs")
	}
	for _, entry := range catalog.Models {
		if entry.Slug == model && (entry.UseResponsesLite == nil || *entry.UseResponsesLite) {
			return nil, errors.New("bundled Codex Luna protocol differs")
		}
	}
	return data, nil
}
