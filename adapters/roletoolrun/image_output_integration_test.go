package roletoolrun_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"strings"
	"testing"

	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolrun"
)

func TestRunPersonalRoleImageReturnsValidatedPNGOnlyAfterSuccessfulCommand(t *testing.T) {
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(struct {
		MIMEType string `json:"mimeType"`
		Data     string `json:"data"`
	}{"image/png", base64.StdEncoding.EncodeToString(pngBytes.Bytes())})
	if err != nil {
		t.Fatal(err)
	}
	escapedEnvelope := strings.NewReplacer("{", `\173`, "}", `\175`).Replace(string(envelope))
	tool := orchv1.PersonalRoleTool{
		Name: "observe", Purpose: "Capture a view.", WhenToUse: "When visual context is needed.",
		Command: fmt.Sprintf("printf '%%b' '%s'", escapedEnvelope), ImageOutputVersion: orchv1.PersonalRoleImageOutputVersionPNGBase64V1,
	}
	run, err := (roletoolrun.Executor{}).RunPersonalRoleImage(context.Background(), t.TempDir(), tool, nil)
	if err != nil || run.Code != "" || run.ExitCode != 0 || run.ImageMIMEType != "image/png" || !bytes.Equal(run.ImageData, pngBytes.Bytes()) {
		t.Fatalf("valid image run = %+v, %v", run, err)
	}

	for name, command := range map[string]string{"invalid envelope": "printf nope", "failed process": "false"} {
		t.Run(name, func(t *testing.T) {
			failedTool := tool
			failedTool.Command = command
			failed, runErr := (roletoolrun.Executor{}).RunPersonalRoleImage(context.Background(), t.TempDir(), failedTool, nil)
			if runErr != nil || failed.Code == "" || len(failed.ImageData) != 0 || failed.ImageMIMEType != "" {
				t.Fatalf("failed image run = %+v, %v", failed, runErr)
			}
		})
	}

	legacy := tool
	legacy.ImageOutputVersion = 0
	if _, err := (roletoolrun.Executor{}).RunPersonalRoleImage(context.Background(), t.TempDir(), legacy, nil); err == nil {
		t.Fatal("legacy tool unexpectedly produced typed image output")
	}
}
