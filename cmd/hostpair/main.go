// Command hostpair creates a sealed machine identity and proves a one-use approval. Mode
// personal proves an owner approval for an owner's computer; mode shared proves the one-time
// token of a shared worker that an administrator created in the panel (D-92). It performs
// enrollment and local SDK key setup. Provider calls and execution remain in hostworker.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/personalclient"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"
)

// Enrollment modes of hostpair.
const (
	modePersonal = "personal"
	modeShared   = "shared"
)

// buildRelease is the release label of this build, set by release/build.sh with -ldflags; -version prints it.
//
//nolint:gochecknoglobals // set at link time by release/build.sh (-X main.buildRelease)
var buildRelease string

func main() {
	mode := flag.String("mode", modePersonal, "personal (owner computer) or shared (administrator-created worker)")
	action := flag.String("action", "", "generate, secure, protect, resume, public, enroll, install-start, install-wait or provider-key")
	root := flag.String("key-root", "", "absolute private directory for the machine's keys")
	provider := flag.String("provider", "", "provider-key: SDK provider (gemini or deepseek)")
	removeProviderKey := flag.Bool("remove-provider-key", false, "provider-key: remove the saved key instead of reading stdin")
	installID := flag.String("install-id", "", "install-wait: the id of the connection request that install-start printed")
	challenge := flag.String("challenge-file", "", "enrollment JSON: personal mode takes the owner-approved enrollment response, shared mode the create response of the panel; - reads it from stdin")
	version := flag.Bool("version", false, "print the release label of this build and exit")
	// Without the flag there is no answer, which is no consent (review r4-computer U01): the program passes the owner's answer.
	ownLogin := flag.String("own-login", "no", "personal enroll: the owner's answer to «use my sign-in in Claude/Codex» (D-165), yes or no; no when absent")
	flag.Parse()
	if *version {
		fmt.Println(buildRelease)
		return
	}
	if *ownLogin != "yes" && *ownLogin != "no" {
		fmt.Fprintln(os.Stderr, "-own-login must be yes or no")
		os.Exit(2)
	}
	var err error
	switch *action {
	case actionProviderKey:
		if flag.NArg() != 0 {
			err = errors.New("provider-key accepts the credential only on standard input")
		} else {
			err = runProviderKey(*mode, *root, *provider, *removeProviderKey)
		}
	case actionInstallStart, actionInstallWait:
		// The token of the page is read from stdin through -challenge-file -, never from the command line (D-177).
		err = runInstall(context.Background(), *action, *root, *challenge, *installID)
	default:
		err = run(context.Background(), *mode, *action, *root, *challenge, *ownLogin == "yes")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		if errors.Is(err, errNoKey) {
			os.Exit(exitNoKey)
		}
		os.Exit(1)
	}
}

// exitNoKey is the exit status of -action public when the machine has no key yet; the Orchestrator
// reads it as "generate one", every other failure as a fault.
const exitNoKey = 3

// errNoKey says the machine key does not exist (as opposed to one that cannot be read).
var errNoKey = errors.New("no machine key")

// keyFile is the name of the sealed machine key inside the key root (package personalkey).
const keyFile = "machine-key.json"

// EnrollmentSigner leaves the proof-authorized enrollment request free of an operator assertion.
type enrollmentSigner struct{}

func (enrollmentSigner) Sign(_ *http.Request, _ string) error { return nil }

func run(ctx context.Context, mode, action, root, challengePath string, ownLogin bool) error {
	if mode != modePersonal && mode != modeShared {
		return errors.New("-mode must be personal or shared")
	}
	cfg, err := config.LoadHostPair()
	if err != nil {
		return err
	}
	hostID := cfg.HostID
	if action == "protect" && mode == modePersonal && cfg.VaultKeyID == config.DeviceVaultID {
		return personalkey.ProtectBeforeReset(root)
	}
	if action == "resume" && mode == modePersonal && cfg.VaultKeyID == config.DeviceVaultID {
		if cfg.OrchURL == "" {
			return personalkey.ErrUnavailable
		}
		store, err := personalkey.Open(root, cfg.VaultKeyID, nil, false)
		if err != nil {
			return err
		}
		identity, key, err := store.Load(hostID)
		if err != nil {
			return err
		}
		defer clear(key)
		if err := verifyReplacement(ctx, cfg.OrchURL, identity, key); err != nil {
			return err
		}
		return personalkey.CompleteReplacement(root)
	}
	if action == "secure" && mode == modePersonal && cfg.VaultKeyID == config.DeviceVaultID {
		identity, err := personalkey.PrepareReplacement(root, hostID)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(identity)
	}
	if mode == modeShared && cfg.VaultKeyID == config.DeviceVaultID {
		return personalkey.ErrUnavailable
	}
	store, err := personalkey.Open(root, cfg.VaultKeyID, cfg.VaultKeys, action == "generate")
	if err != nil {
		return err
	}
	switch action {
	case "public":
		// Reads the key that exists; it never creates one.
		if _, err := os.Lstat(filepath.Join(root, store.FileName())); errors.Is(err, os.ErrNotExist) {
			return errNoKey
		}
		identity, _, err := store.Load(hostID)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(identity)
	case "generate":
		identity, err := store.Create(hostID)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(identity)
	case "enroll":
		identity, key, err := store.Load(hostID)
		if err != nil {
			return err
		}
		if mode == modeShared {
			return enrollShared(ctx, cfg, identity, key, challengePath)
		}
		challenge, err := readChallenge(challengePath)
		if err != nil {
			return err
		}
		if challenge.HostID != identity.HostID || !challenge.ExpiresAt.After(time.Now()) {
			return errors.New("pairing approval is expired or belongs to another machine")
		}
		proof, err := personalclient.ProveAnswer(challenge, identity.PublicKey, key, ownLogin)
		if err != nil {
			return err
		}
		url := cfg.OrchURL
		if url == "" {
			return errors.New("HOST_ORCH_URL is required")
		}
		client := personalclient.New(machinehttp.NewClient(url, 10*time.Second, enrollmentSigner{}))
		worker, err := client.Enroll(ctx, proof)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(worker)
	default:
		return errors.New("-action must be generate, public or enroll")
	}
}

// readBounded reads a small approval file without following symlinks; the path "-" is stdin, so
// a one-time token never has to touch the disk.
func readBounded(path string) ([]byte, error) {
	if path == "-" {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 8193))
		if err != nil || len(raw) > 8192 {
			return nil, errors.New("pairing approval file unavailable")
		}
		return raw, nil
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, errors.New("pairing approval file unavailable")
	}
	defer root.Close() //nolint:errcheck // read-only directory descriptor
	file, err := root.OpenFile(filepath.Base(path), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, errors.New("pairing approval file unavailable")
	}
	raw, err := io.ReadAll(io.LimitReader(file, 8193))
	closeErr := file.Close()
	if err != nil || closeErr != nil || len(raw) > 8192 {
		return nil, errors.New("pairing approval file unavailable")
	}
	return raw, nil
}

func readChallenge(path string) (personalv1.ChallengeResponse, error) {
	raw, err := readBounded(path)
	if err != nil {
		return personalv1.ChallengeResponse{}, err
	}
	var challenge personalv1.ChallengeResponse
	if json.Unmarshal(raw, &challenge) != nil || wire.CheckVersion(challenge.V) != nil || challenge.ID == "" || challenge.OwnerID == "" || challenge.Token == "" {
		return challenge, errors.New("invalid pairing approval")
	}
	return challenge, nil
}
