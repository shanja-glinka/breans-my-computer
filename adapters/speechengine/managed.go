package speechengine

import (
	"context"
	"os"
	"runtime"
	"strconv"
	"syscall"

	"github.com/shanja-glinka/breans-speech/client"
)

// ManagedSocket selects a supervised tunnel only for an explicitly enrolled
// Linux account. Neither a job nor the environment supplies the destination.
// Keep the enrollment separate from the volatile socket so a lost connection
// can never cause a local engine to start.
func ManagedSocket() (string, error) {
	if runtime.GOOS != "linux" {
		return "", nil
	}
	uid := strconv.Itoa(os.Geteuid())
	path := "/etc/breans-speech/clients/" + uid
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", Failure("policy_denied")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || st.Uid != 0 {
		return "", Failure("policy_denied")
	}
	return "/run/breans-speech-" + uid + "/service.sock", nil
}

// Managed connects to the operator's endpoint without local process ownership.
func Managed(ctx context.Context, socket string) (*client.Client, error) {
	c, err := client.Attach(ctx, socket, Version())
	if err != nil {
		return nil, Problem(err)
	}
	return c, nil
}
