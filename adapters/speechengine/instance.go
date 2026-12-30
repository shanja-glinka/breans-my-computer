package speechengine

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"runtime/debug"
	"time"

	"github.com/shanja-glinka/breans-speech/client"
)

// WorkerSocket carries the private wake-up address to the supervised Work core.
const WorkerSocket = "BREANS_WORKER_SPEECH_SOCKET"

// Version returns the version of the compiled client, including the commit of a pseudo-version.
func Version() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/shanja-glinka/breans-speech" {
				return dep.Version
			}
		}
	}
	return ""
}

// Connect checks exact equality even on rollback, where the client's usual compatibility
// rule would allow reuse of a newer service.
func Connect(ctx context.Context, home, executable string) (*client.Client, error) {
	version := Version()
	if version == "" || home == "" || executable == "" {
		return nil, Failure("version_conflict")
	}
	c, err := client.Connect(ctx, client.Options{Home: home, Executable: executable, Version: version, IdleExit: new(time.Duration)})
	if err != nil {
		return nil, Problem(err)
	}
	status, err := c.Status(ctx)
	if err != nil {
		c.Close()
		return nil, Problem(err)
	}
	if status.Version != version || status.Draining {
		c.Close()
		return nil, Failure("version_conflict")
	}
	return c, nil
}

// Instance is the worker's reply to a wake-up. Audio only travels over the service's own socket.
type Instance struct {
	Home    string
	Managed bool
	Failure Failure
}

// Attach asks the running worker to start its service, then connects without an executable
// that could start an unsupervised instance if the worker shuts down in the meantime.
func Attach(ctx context.Context, address string) (*client.Client, error) {
	if address == "" {
		return nil, Failure("service_unavailable")
	}
	wait, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(wait, "unix", address)
	if err != nil {
		return nil, Failure("service_unavailable")
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(wait, func() { _ = conn.Close() })
	defer stop()
	var instance Instance
	if json.NewDecoder(io.LimitReader(conn, 8192)).Decode(&instance) != nil {
		return nil, Failure("service_unavailable")
	}
	if instance.Failure != "" {
		return nil, instance.Failure
	}
	if instance.Managed {
		socket, err := ManagedSocket()
		if err != nil || socket == "" {
			return nil, Failure("policy_denied")
		}
		return Managed(ctx, socket)
	}
	return Connect(ctx, instance.Home, os.DevNull)
}
