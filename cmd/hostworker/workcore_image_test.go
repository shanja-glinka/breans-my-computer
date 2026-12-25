package main

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

func TestSupervisedWorkCoreReceivesImageKeyOnlyByDescriptor(t *testing.T) {
	t.Parallel()
	const fakeKey = "synthetic-image-provider-key"
	for _, withAssistant := range []bool{false, true} {
		t.Run(fmt.Sprint(withAssistant), func(t *testing.T) {
			core := newFakeCore(t, "0123456789ab", workv1.Version)
			var log, output bytes.Buffer
			s := core.supervisor(t.TempDir(), &log)
			s.Output = &output
			if withAssistant {
				lane := &localLane{socketPath: "/synthetic-lane", secret: bytes.Repeat([]byte{0x61}, 32)}
				s.Inherit = lane.workCoreFiles
			}
			fixture := fmt.Sprintf(`#!/bin/sh
if [ "$1" = version ]; then
  [ -z "$WORKCORE_IMAGE_GENERATION_KEY_FD" ] || exit 10
  printf '%%s\n' '{"release":"0123456789ab","protocol":%d,"features":["%s"]}'
  exit 0
fi
[ "$*" = "serve --executor=core" ] || exit 11
[ -z "$HOST_WORK_IMAGE_GENERATION_API_KEY" ] || exit 12
[ -z "$MESSENGER_IMAGE_GENERATION_API_KEY" ] || exit 13
case "$WORKCORE_IMAGE_GENERATION_KEY_FD" in
  3) [ -z "$WORKCORE_ASSISTANT_SECRET_FD" ] || exit 14; IFS= read -r image_key <&3 || : ;;
  4) [ "$WORKCORE_ASSISTANT_SECRET_FD" = 3 ] || exit 15; IFS= read -r image_key <&4 || :
     IFS= read -r assistant_key <&3 || :
     [ "$assistant_key" = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" ] || exit 16 ;;
  *) exit 17 ;;
esac
[ "$image_key" = "%s" ] || exit 18
exit 0
`, workv1.Version, workbridgev1.CapabilityWorkImageGenerationV1, fakeKey)
			if err := os.WriteFile(core.binary(), []byte(fixture), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := s.checkVersion(t.Context()); err != nil || s.ImageGeneration() {
				t.Fatalf("the version probe alone made a provider available: %v", err)
			}
			s.configureImageProvider(fakeKey)
			if err := s.checkVersion(t.Context()); err != nil || !s.ImageGeneration() {
				t.Fatalf("the version check rejected a configured provider: %v", err)
			}
			for range 2 {
				if code, err := s.runOnce(t.Context(), core.binary()); code != 0 || err != nil {
					t.Fatalf("verified child could not consume image and assistant credentials: %d %v", code, err)
				}
			}
			if strings.Contains(log.String(), fakeKey) || strings.Contains(output.String(), fakeKey) {
				t.Fatal("image provider key appeared in child or supervisor output")
			}
		})
	}
}
