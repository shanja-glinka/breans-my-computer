package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/serviceauth"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/personalclient"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"
)

// The one-command connection of an own computer (D-177): install-start presents the install token of the page with the
// machine's key and prints the request with its human code; install-wait polls with requests signed by that key and, once
// the owner confirmed in the browser, enrolls with the pairing approval it receives, the same proof as the manual enroll.
const (
	actionInstallStart = "install-start"
	actionInstallWait  = "install-wait"
	// installPollEvery is how long install-wait pauses between two questions.
	installPollEvery = 2 * time.Second
	// installWaitLimit bounds one install-wait; the request itself expires sooner.
	installWaitLimit = 15 * time.Minute
	// installPollFailures is how many questions in a row may fail on the network before install-wait gives up.
	installPollFailures = 15
	// maxInstallToken bounds the token read from the input.
	maxInstallToken = 128
)

// installAPI is the machine side of the Orchestrator the flow needs; the production client is personalclient.Client.
type installAPI interface {
	InstallStart(context.Context, personalv1.InstallStartRequest) (personalv1.InstallStarted, error)
	InstallPoll(context.Context, personalv1.InstallPollRequest) (personalv1.InstallPollResponse, error)
	Enroll(context.Context, personalv1.EnrollRequest) (personalv1.Worker, error)
}

// installStartOut is what install-start prints for the launcher script: the request and the code to show the person.
type installStartOut struct {
	ID        string    `json:"id"`
	UserCode  string    `json:"userCode"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func runInstall(ctx context.Context, action, root, tokenPath, installID string) error {
	cfg, err := config.LoadHostPair()
	if err != nil {
		return err
	}
	if cfg.OrchURL == "" {
		return errors.New("HOST_ORCH_URL is required")
	}
	store, err := personalkey.Open(root, cfg.VaultKeyID, cfg.VaultKeys, false)
	if err != nil {
		return err
	}
	identity, key, err := store.Load(cfg.HostID)
	if err != nil {
		return err
	}
	defer clear(key)
	_, legacyErr := os.Lstat(filepath.Join(filepath.Dir(root), "vault.key"))
	replacing := cfg.VaultKeyID == config.DeviceVaultID && !errors.Is(legacyErr, os.ErrNotExist)
	api := personalclient.New(machinehttp.NewClient(cfg.OrchURL, 10*time.Second, enrollmentSigner{}))
	switch action {
	case actionInstallStart:
		raw, err := readBounded(tokenPath)
		if err != nil {
			return errors.New("install token unavailable")
		}
		var previous ed25519.PrivateKey
		if replacing {
			previous, err = personalkey.Previous(root, cfg.HostID)
			if err != nil {
				return err
			}
			defer clear(previous)
		}
		return installStart(ctx, api, identity, key, previous, strings.TrimSpace(string(raw)), os.Stdout)
	default:
		if err := installWait(ctx, api, identity, key, installID, installPollEvery, installWaitLimit, os.Stdout); err != nil {
			return err
		}
		if replacing {
			return personalkey.CompleteReplacement(root)
		}
		return nil
	}
}

// machineLabels are what the program says about itself so the owner can match the code with the computer in front of them.
func machineLabels() (name, osName string) {
	name, _ = os.Hostname()
	switch runtime.GOOS {
	case "darwin":
		osName = "macOS"
	case "linux":
		osName = "Linux"
	default:
		osName = runtime.GOOS
	}
	return name, osName + " " + runtime.GOARCH
}

func installStart(ctx context.Context, api installAPI, identity personalkey.Identity, key, previous ed25519.PrivateKey, token string, out io.Writer) error {
	if token == "" || len(token) > maxInstallToken {
		return errors.New("invalid install token")
	}
	name, osName := machineLabels()
	req, err := personalclient.ProveInstallStart(token, identity.HostID, name, osName, identity.PublicKey, key)
	if err != nil {
		return err
	}
	if previous != nil {
		req.PreviousSignature = ed25519.Sign(previous, personalv1.ReplacementProof(req.Signature))
	}
	started, err := api.InstallStart(ctx, req)
	if err != nil {
		return fmt.Errorf("the connection request was refused: %w", err)
	}
	return json.NewEncoder(out).Encode(installStartOut{ID: started.ID, UserCode: started.UserCode, ExpiresAt: started.ExpiresAt})
}

func installWait(ctx context.Context, api installAPI, identity personalkey.Identity, key ed25519.PrivateKey, id string, every, limit time.Duration, out io.Writer) error {
	if id == "" || len(id) > 64 {
		return errors.New("invalid request id")
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	failures := 0
	for {
		poll, err := personalclient.SignInstallPoll(id, time.Now(), identity.PublicKey, key)
		if err != nil {
			return err
		}
		answer, err := api.InstallPoll(ctx, poll)
		switch {
		case err != nil:
			failures++
			if failures >= installPollFailures || ctx.Err() != nil {
				return fmt.Errorf("the connection request could not be followed: %w", err)
			}
		case answer.State == "expired":
			return errors.New("the connection request expired: start again from the page")
		case answer.State == "connected":
			// The enrollment committed while its answer was lost: the server proves, by the request's own key, that this very
			// computer is enrolled, so the local setup is completed instead of leaving a connected computer without its files.
			return json.NewEncoder(out).Encode(personalv1.Worker{HostID: identity.HostID, State: "active"})
		case answer.State == "approved" && answer.Challenge != nil:
			if answer.Challenge.HostID != identity.HostID {
				return errors.New("pairing approval belongs to another machine")
			}
			// Nothing is asked here: a computer connected with its program alone has no sign-in to use yet (D-173).
			proof, err := personalclient.ProveAnswer(*answer.Challenge, identity.PublicKey, key, false)
			if err != nil {
				return err
			}
			worker, err := api.Enroll(ctx, proof)
			if err != nil {
				// The answer may be lost after the enrollment committed: the next signed poll tells (connected), or hands out
				// a fresh approval when nothing was enrolled. The failures in a row are bounded like the failed polls.
				failures++
				if failures >= installPollFailures || ctx.Err() != nil {
					return fmt.Errorf("the enrollment could not be completed: %w", err)
				}
			} else {
				return json.NewEncoder(out).Encode(worker)
			}
		default:
			failures = 0
		}
		select {
		case <-ctx.Done():
			return errors.New("the connection request was not confirmed in time: start again from the page")
		case <-time.After(every):
		}
	}
}

// verifyReplacement checks the staged key against current server authority.
// This works even after the transient approval and its poll record have expired.
func verifyReplacement(ctx context.Context, url string, identity personalkey.Identity, key ed25519.PrivateKey) error {
	signer, err := serviceauth.NewPersonalSigner(key, identity.HostID, identity.Generation)
	if err != nil {
		return err
	}
	client := machinehttp.NewClient(url, 10*time.Second, signer)
	var out personalv1.ScopeResponse
	if err := client.Post(ctx, personalv1.ScopePath, hostv1.RouteClass, wire.V1(), &out); err != nil {
		return err
	}
	if wire.CheckVersion(out.ContractVersion()) != nil || out.State != "active" {
		return personalkey.ErrUnavailable
	}
	return nil
}
