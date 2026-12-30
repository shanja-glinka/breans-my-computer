package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/shanja-glinka/breans-speech/client"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/speechengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/videoengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

func writeSpeechConfig(home, name, data string) error {
	path := filepath.Join(home, name)
	f, err := os.CreateTemp(home, ".config-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.WriteString(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func (t *speechTools) connect(ctx context.Context) (*client.Client, error) {
	if !t.Ready() {
		return nil, speechengine.Failure("preparing")
	}
	if t.managed != "" {
		c, err := speechengine.Managed(ctx, t.managed)
		if err != nil && ctx.Err() == nil {
			t.ready.Store(false)
		}
		return c, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	exe, err := t.verify(ctx)
	if err != nil {
		return nil, speechengine.Failure("preparing")
	}
	// The video tools may have arrived after the first dictation. A changed settings
	// file makes the client drain the old service before admitting the next recording.
	settings := ""
	if t.program != "" {
		root, _ := videoengine.ToolsRoot(t.program, "")
		if video, err := videoengine.Locate(root); err == nil {
			ffmpeg, err := video.FFmpeg()
			if err != nil {
				return nil, speechengine.Failure("pack_corrupt")
			}
			settings = "ffmpeg_path = " + strconv.Quote(ffmpeg) + "\n"
		}
	}
	if t.settings != settings || !t.configured {
		if err := writeSpeechConfig(t.home, "settings.toml", settings); err != nil {
			return nil, err
		}
		t.settings, t.configured = settings, true
	}
	return speechengine.Connect(ctx, t.home, exe)
}

func speechProgram(layout *personalupdate.Layout, version string) func(context.Context) (string, error) {
	if layout != nil {
		return func(ctx context.Context) (string, error) {
			keys, err := builtinKeys()
			if err != nil {
				return "", err
			}
			return (personalupdate.Updater{Layout: *layout, Builtin: keys, Feed: httpFeed}).EnsureSpeech(ctx, version)
		}
	}
	return func(context.Context) (string, error) {
		exe, err := os.Executable()
		if err != nil {
			return "", err
		}
		exe, err = filepath.EvalSymlinks(exe)
		if err != nil {
			return "", err
		}
		path := filepath.Join(filepath.Dir(exe), personalupdate.SpeechProgram)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o122 != 0o100 {
			return "", speechengine.Failure("service_unavailable")
		}
		return path, nil
	}
}

func startSpeech(loops *hostworker.Loops, cfg config.HostWorkerConfig, http *machinehttp.Client, state string, layout *personalupdate.Layout, version string, log *slog.Logger) *speechTools {
	if cfg.Fake {
		// HOST_FAKE replaces the provider CLIs only. A stand that built the speech program beside the worker recognises for real.
		if _, err := speechProgram(nil, "")(context.Background()); err != nil {
			return nil
		}
	}
	t := &speechTools{home: filepath.Join(state, "speech"), verify: speechProgram(layout, version), personal: cfg.PersonalKeyRoot != "", log: log}
	if layout != nil {
		t.program = layout.Home
	}
	t.managed, t.enrollmentErr = speechengine.ManagedSocket()
	t.loop = hostworker.NewSpeech(hostclient.NewSpeech(http, cfg.HostID), t, true, log)
	loops.Go(func(ctx context.Context) {
		if t.managed != "" {
			t.loop.RunManaged(ctx)
			return
		}
		t.loop.Run(ctx)
		t.mu.Lock()
		defer t.mu.Unlock()
		stop, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := client.Stop(stop, t.home); err != nil {
			log.WarnContext(stop, "speech stop failed", slog.String("reason", speechengine.Problem(err).Error()))
		}
	})
	return t
}

// share gives only the supervised core a short, private address, even for long home paths.
func (t *speechTools) share(loops *hostworker.Loops, core *workCoreSupervisor) {
	if t == nil {
		return
	}
	dir, err := os.MkdirTemp("/tmp", "breans-speech-")
	if err != nil {
		t.log.Warn("speech wake-up directory unavailable")
		return
	}
	address := filepath.Join(dir, "wake")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		_ = os.Remove(dir)
		t.log.Warn("speech wake-up socket unavailable")
		return
	}
	core.Env = append(core.Env, speechengine.WorkerSocket+"="+address)
	loops.Go(func(ctx context.Context) {
		defer func() { _ = os.Remove(dir) }()
		defer func() { _ = listener.Close() }()
		stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
		defer stop()
		for ctx.Err() == nil {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			reply := speechengine.Instance{Home: t.home, Managed: t.managed != ""}
			c, err := t.connect(ctx)
			if err != nil {
				reply.Failure = speechengine.Problem(err)
			} else {
				c.Close()
			}
			_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
			_ = json.NewEncoder(conn).Encode(reply)
			_ = conn.Close()
		}
	})
}
