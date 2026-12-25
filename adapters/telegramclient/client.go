package telegramclient

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

const (
	// defaultMaxFile is the size cap of one download or upload when the options set none.
	defaultMaxFile = 50 << 20
	// defaultLoginTTL is how long a QR login waits for the scan when the options set none.
	defaultLoginTTL = 3 * time.Minute
	// loginKeep is how long a finished login stays readable before it is dropped.
	loginKeep = 30 * time.Minute
	// closeWait bounds how long Close waits for the connection to stop.
	closeWait = 10 * time.Second
)

// Sealer seals and opens the session file with a key the host owns. The aad argument binds the sealed value to its purpose.
type Sealer interface {
	// Seal encrypts and authenticates plain under aad.
	Seal(plain, aad []byte) ([]byte, error)
	// Open decrypts sealed under aad and fails when the value was changed or belongs to another purpose.
	Open(sealed, aad []byte) ([]byte, error)
}

// Options configures a Client. Only the host's wiring sets them; the package reads no environment.
type Options struct {
	// APIID is the application id of Breans. Zero, or an empty APIHash, leaves the client unconfigured.
	APIID int
	// APIHash is the application hash of Breans.
	APIHash string
	// StateDir is the host state directory; the session and the media live under its telegram folder.
	StateDir string
	// Sealer seals the session file. It is required when the client is configured.
	Sealer Sealer
	// Now returns the current time; nil means the wall clock in UTC.
	Now func() time.Time
	// Logger receives operational messages; nil means slog.Default. Messages never carry tokens or passwords.
	Logger *slog.Logger
	// MaxDownload caps one downloaded file in bytes; zero means 50 MiB.
	MaxDownload int64
	// MaxUpload caps one uploaded file in bytes; zero means 50 MiB.
	MaxUpload int64
	// LoginTTL is how long a QR login waits for the scan; zero means three minutes.
	LoginTTL time.Duration
}

// Client is the host's Telegram capability. It implements [orchestration.TelegramClient].
type Client struct {
	configured  bool
	apiID       int
	apiHash     string
	storage     *sessionStorage
	peers       *peerCache
	peerStore   *peerStore
	mediaDir    string
	dispatcher  tg.UpdateDispatcher
	loggedIn    qrlogin.LoggedIn
	now         func() time.Time
	log         *slog.Logger
	maxUpload   int64
	maxDownload int64
	loginTTL    time.Duration
	dial        dialFunc
	restartMin  time.Duration
	restartMax  time.Duration

	mu         sync.Mutex
	started    bool
	closed     bool
	base       context.Context
	cancel     context.CancelFunc
	supervised chan struct{}
	cur        *link
	logins     map[string]*login
}

// login is one QR login. Its fields change under Client.mu.
type login struct {
	phase    orchestration.TelegramLoginPhase
	tokenURL string
	expires  time.Time
	hint     string
	errCode  string
	created  time.Time
	password chan string
	cancel   context.CancelFunc
}

var _ orchestration.TelegramClient = (*Client)(nil)

// New builds a client. Zero APIID or an empty APIHash yields an unconfigured client whose methods all
// return orchestration.ErrTelegramNotConfigured. A configured client needs a StateDir and a Sealer; it loads the
// saved peer cache and makes no connection until the first call.
func New(opts Options) (*Client, error) {
	c := &Client{
		configured:  opts.APIID != 0 && opts.APIHash != "",
		apiID:       opts.APIID,
		apiHash:     opts.APIHash,
		now:         opts.Now,
		log:         opts.Logger,
		maxUpload:   opts.MaxUpload,
		maxDownload: opts.MaxDownload,
		loginTTL:    opts.LoginTTL,
		restartMin:  restartMinDelay,
		restartMax:  restartMaxDelay,
		logins:      map[string]*login{},
		peers:       newPeerCache(),
	}
	c.dial = c.dialTelegram
	if c.now == nil {
		c.now = func() time.Time { return time.Now().UTC() }
	}
	if c.log == nil {
		c.log = slog.Default()
	}
	if c.maxUpload <= 0 {
		c.maxUpload = defaultMaxFile
	}
	if c.maxDownload <= 0 {
		c.maxDownload = defaultMaxFile
	}
	if c.loginTTL <= 0 {
		c.loginTTL = defaultLoginTTL
	}
	if opts.StateDir != "" {
		c.mediaDir = mediaDirOf(opts.StateDir)
	}
	if !c.configured {
		return c, nil
	}
	if opts.StateDir == "" {
		return nil, errors.New("telegramclient: StateDir is required when telegram is configured")
	}
	if opts.Sealer == nil {
		return nil, errors.New("telegramclient: Sealer is required when telegram is configured")
	}
	dir := filepath.Join(opts.StateDir, "telegram")
	c.storage = &sessionStorage{dir: dir, path: filepath.Join(dir, "session.sealed"), sealer: opts.Sealer, log: c.log}
	c.peerStore = newPeerStore(dir, opts.Sealer, c.log, c.peers, peerSaveDelay)
	c.peerStore.load(context.Background())
	c.dispatcher = tg.NewUpdateDispatcher()
	c.loggedIn = qrlogin.OnLoginToken(c.dispatcher)
	return c, nil
}

// Close stops the connection, ends the running logins and saves the peer cache. It waits a short time for the
// connection to stop.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	started, cancel, supervised := c.started, c.cancel, c.supervised
	c.mu.Unlock()
	var err error
	if started {
		cancel()
		select {
		case <-supervised:
		case <-time.After(closeWait):
			err = fmt.Errorf("telegram connection did not stop within %s", closeWait)
		}
	}
	if c.peerStore != nil {
		err = errors.Join(err, c.peerStore.flush())
	}
	return err
}

// withConn runs fn on the connection.
func withConn[T any](ctx context.Context, c *Client, fn func(cn *conn) (T, error)) (T, error) {
	cn, err := c.session(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	return fn(cn)
}

// withConnErr runs an action that returns only an error on the connection.
func withConnErr(ctx context.Context, c *Client, fn func(cn *conn) error) error {
	_, err := withConn(ctx, c, func(cn *conn) (struct{}, error) { return struct{}{}, fn(cn) })
	return err
}

// Status reports whether Telegram is configured and whether the session is logged in.
func (c *Client) Status(ctx context.Context) (orchestration.TelegramStatus, error) {
	if !c.configured {
		return orchestration.TelegramStatus{}, orchestration.ErrTelegramNotConfigured
	}
	return withConn(ctx, c, func(cn *conn) (orchestration.TelegramStatus, error) { return cn.status(ctx) })
}

// Logout ends the session with Telegram and removes its stored key and the peer cache.
func (c *Client) Logout(ctx context.Context) error {
	cn, err := c.session(ctx)
	if err != nil {
		return err
	}
	if err := cn.logout(ctx); err != nil {
		return err
	}
	if err := c.storage.remove(); err != nil {
		return fmt.Errorf("remove telegram session: %w", err)
	}
	if err := c.peerStore.clear(); err != nil {
		return fmt.Errorf("remove telegram peer cache: %w", err)
	}
	return nil
}

// StartQRLogin starts a QR login in the client goroutine and returns its id. A login that was still
// waiting is superseded, because the account can scan only one code at a time.
func (c *Client) StartQRLogin(ctx context.Context) (string, error) {
	id, err := newLoginID()
	if err != nil {
		return "", fmt.Errorf("telegram login id: %w", err)
	}
	if err := c.startLogin(ctx, id, false); err != nil {
		return "", err
	}
	return id, nil
}

// StartQRLoginAs starts a QR login again under the id of the owner's login window («Get a new code», IMPL-084 9.12): an ended login of
// the id is replaced. An account that is already logged in gets a login that is done at once, so the window reads «connected» instead of
// waiting for a code; a login of the id that still runs is the same request delivered again and starts nothing.
func (c *Client) StartQRLoginAs(ctx context.Context, id string) error {
	if !ValidLoginID(id) {
		return errInvalid("login id")
	}
	return c.startLogin(ctx, id, true)
}

// ValidLoginID reports whether id has the shape of the login handle of a window: 1 to 64 latin letters, digits, "_" or "-" (the ids this
// client makes are 32 hex digits; a window keeps the handle the assistant wrote).
func ValidLoginID(id string) bool {
	return orchv1.ValidTelegramLoginID(id)
}

// startLogin starts the login id. doneIfLoggedIn records a finished login for an account that is already logged in instead of refusing.
func (c *Client) startLogin(ctx context.Context, id string, doneIfLoggedIn bool) error {
	cn, err := c.session(ctx)
	if err != nil {
		return err
	}
	st, err := cn.status(ctx)
	if err != nil {
		return err
	}
	if st.LoggedIn && !doneIfLoggedIn {
		return orchestration.ErrTelegramAlreadyLoggedIn
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return orchestration.ErrTelegramClosed
	}
	if old, known := c.logins[id]; known && !terminal(old.phase) {
		// The same request delivered again: the login it started still runs.
		c.mu.Unlock()
		return nil
	}
	if st.LoggedIn {
		c.pruneLocked()
		c.logins[id] = &login{phase: orchestration.TelegramLoginDone, created: c.now(), password: make(chan string, 1), cancel: func() {}}
		c.mu.Unlock()
		return nil
	}
	lctx, cancel := context.WithTimeout(c.base, c.loginTTL)
	lg := &login{
		phase:    orchestration.TelegramLoginWaitingScan,
		created:  c.now(),
		password: make(chan string, 1),
		cancel:   cancel,
	}
	c.supersedeLocked()
	c.pruneLocked()
	c.logins[id] = lg
	c.mu.Unlock()
	// A signal left by an earlier login must not end this one before its code is scanned.
	select {
	case <-c.loggedIn:
	default:
	}
	go c.runLogin(lctx, cn, lg)
	return nil
}

// newLoginID returns a random login id.
func newLoginID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// supersedeLocked ends the logins that still wait. The caller holds c.mu.
func (c *Client) supersedeLocked() {
	for _, lg := range c.logins {
		if !terminal(lg.phase) {
			lg.phase, lg.errCode, lg.tokenURL = orchestration.TelegramLoginFailed, "superseded", ""
			lg.cancel()
		}
	}
}

// pruneLocked drops finished logins that are old enough. The caller holds c.mu.
func (c *Client) pruneLocked() {
	cutoff := c.now().Add(-loginKeep)
	for id, lg := range c.logins {
		if terminal(lg.phase) && lg.created.Before(cutoff) {
			delete(c.logins, id)
		}
	}
}

// terminal reports whether a login phase is final.
func terminal(p orchestration.TelegramLoginPhase) bool {
	return p == orchestration.TelegramLoginDone || p == orchestration.TelegramLoginFailed || p == orchestration.TelegramLoginExpired
}

// runLogin shows the QR codes of a login and waits for the account to accept one.
func (c *Client) runLogin(ctx context.Context, cn *conn, lg *login) {
	defer lg.cancel()
	err := c.showCodes(ctx, cn, lg)
	if tgerr.Is(err, "AUTH_RESTART") && ctx.Err() == nil {
		// Telegram drops an authorization left unfinished (a login that stopped at the password) with AUTH_RESTART on the next one and
		// accepts the one after it: the owner gets the code at once instead of a failure (9.12, live check).
		c.log.InfoContext(ctx, "telegram login restarted at telegram's request")
		err = c.showCodes(ctx, cn, lg)
	}
	switch {
	case err == nil:
		c.settle(lg, orchestration.TelegramLoginDone, "")
	case needsPassword(err):
		c.awaitPassword(ctx, cn, lg)
	default:
		c.fail(ctx, lg, err)
	}
}

// showCodes runs one QR authorization of the login: every code Telegram gives is kept for the window until the account accepts one.
func (c *Client) showCodes(ctx context.Context, cn *conn, lg *login) error {
	_, err := cn.qr.Auth(ctx, c.loggedIn, func(ctx context.Context, t qrlogin.Token) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		if lg.phase == orchestration.TelegramLoginWaitingScan {
			lg.tokenURL = loginTokenURL(t)
			lg.expires = t.Expires()
			// The time a code lives shows that the codes are refreshed; the code itself is never logged.
			c.log.InfoContext(ctx, "telegram login code shown", slog.Int("expires_in_s", int(t.Expires().Sub(c.now()).Seconds())))
		}
		return nil
	})
	return err
}

// loginTokenURL is the link of a QR login code in the form Telegram's own apps draw: base64url without the trailing "=" (gotd keeps the padding).
func loginTokenURL(t qrlogin.Token) string {
	return strings.TrimRight(t.URL(), "=")
}

// needsPassword reports whether a QR login stopped at the two-step password.
func needsPassword(err error) bool {
	return tgerr.Is(err, "SESSION_PASSWORD_NEEDED") || errors.Is(err, auth.ErrPasswordAuthNeeded)
}

// awaitPassword waits for the password the owner gives through SubmitPassword, orchestration.TelegramPasswordTTL from now; the scan window of the login no longer
// bounds it. A login superseded or a client closed meanwhile still ends it. A wrong password keeps the login waiting.
func (c *Client) awaitPassword(scan context.Context, cn *conn, lg *login) {
	ctx, cancel := context.WithTimeout(c.base, orchestration.TelegramPasswordTTL)
	defer cancel()
	hint := cn.passwordHint(ctx)
	c.mu.Lock()
	if scan.Err() != nil && !errors.Is(scan.Err(), context.DeadlineExceeded) {
		// Superseded or closed before the password phase began.
		cancel()
	}
	if !terminal(lg.phase) {
		lg.phase, lg.tokenURL, lg.expires, lg.hint, lg.errCode = orchestration.TelegramLoginPasswordNeeded, "", time.Time{}, hint, ""
		scanCancel := lg.cancel
		lg.cancel = func() { scanCancel(); cancel() }
	}
	c.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			c.fail(ctx, lg, ctx.Err())
			return
		case password := <-lg.password:
			// A new try clears the code of the previous wrong password, so the window shows the try as pending, not as refused again.
			c.mu.Lock()
			if !terminal(lg.phase) {
				lg.errCode = ""
			}
			c.mu.Unlock()
			_, err := cn.auth.Password(ctx, password)
			switch {
			case err == nil:
				c.settle(lg, orchestration.TelegramLoginDone, "")
				return
			case tgerr.Is(err, "PASSWORD_HASH_INVALID"):
				c.mu.Lock()
				if !terminal(lg.phase) {
					lg.errCode = "PASSWORD_HASH_INVALID"
				}
				c.mu.Unlock()
			default:
				c.fail(ctx, lg, err)
				return
			}
		}
	}
}

// fail ends a login with a reason. The reason is a code, never the text of an error.
func (c *Client) fail(ctx context.Context, lg *login, err error) {
	phase, code := orchestration.TelegramLoginFailed, "login_failed"
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		phase, code = orchestration.TelegramLoginExpired, "expired"
	case ctx.Err() != nil:
		code = "canceled"
	default:
		if rpc, ok := tgerr.As(err); ok {
			code = rpc.Type
		}
	}
	c.log.WarnContext(ctx, "telegram login ended", slog.String("phase", string(phase)), slog.String("code", code))
	c.settle(lg, phase, code)
}

// settle moves a login to a final phase unless it already ended.
func (c *Client) settle(lg *login, phase orchestration.TelegramLoginPhase, code string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if terminal(lg.phase) {
		return
	}
	lg.phase, lg.errCode, lg.tokenURL, lg.expires = phase, code, "", time.Time{}
}

// LoginState returns the current snapshot of a QR login. The token link is set only while the code waits to be scanned.
func (c *Client) LoginState(loginID string) (orchestration.TelegramLoginState, error) {
	if !c.configured {
		return orchestration.TelegramLoginState{}, orchestration.ErrTelegramNotConfigured
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	lg, ok := c.logins[loginID]
	if !ok {
		return orchestration.TelegramLoginState{}, orchestration.ErrTelegramLoginUnknown
	}
	st := orchestration.TelegramLoginState{State: lg.phase, Error: lg.errCode}
	switch lg.phase {
	case orchestration.TelegramLoginWaitingScan:
		st.TokenURL = lg.tokenURL
		st.Expires = lg.expires
	case orchestration.TelegramLoginPasswordNeeded:
		st.PasswordHint = lg.hint
	}
	return st, nil
}

// SubmitPassword gives the two-step password to a login that waits for it.
func (c *Client) SubmitPassword(ctx context.Context, loginID, password string) error {
	if !c.configured {
		return orchestration.ErrTelegramNotConfigured
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if password == "" {
		return errInvalid("password")
	}
	c.mu.Lock()
	lg, ok := c.logins[loginID]
	waiting := ok && lg.phase == orchestration.TelegramLoginPasswordNeeded
	c.mu.Unlock()
	if !ok {
		return orchestration.ErrTelegramLoginUnknown
	}
	if !waiting {
		return orchestration.ErrTelegramLoginNotWaiting
	}
	select {
	case lg.password <- password:
		return nil
	default:
		return orchestration.ErrTelegramLoginNotWaiting
	}
}

// CancelLogin ends a login that still runs; a finished login is left as it is.
func (c *Client) CancelLogin(loginID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	lg, ok := c.logins[loginID]
	if !ok || terminal(lg.phase) {
		return
	}
	lg.phase, lg.errCode, lg.tokenURL = orchestration.TelegramLoginFailed, "canceled", ""
	lg.cancel()
}

// Dialogs returns one page of the account's chats. A query that names no kinds lists the personal chats only; groups and channels are listed
// when the query names them (D-191 item 5).
func (c *Client) Dialogs(ctx context.Context, q orchestration.TelegramDialogQuery) (orchestration.TelegramDialogPage, error) {
	q.Kinds = dialogKinds(q.Kinds)
	return withConn(ctx, c, func(cn *conn) (orchestration.TelegramDialogPage, error) { return cn.dialogs(ctx, q) })
}

// dialogKinds is the filter of the dialogs a caller asks for: the kinds it names, or the personal chats when it names none.
func dialogKinds(kinds []orchestration.TelegramPeerKind) []orchestration.TelegramPeerKind {
	if len(kinds) == 0 {
		return []orchestration.TelegramPeerKind{orchestration.TelegramPeerUser}
	}
	return kinds
}

// Resolve turns a reference into a canonical peer.
func (c *Client) Resolve(ctx context.Context, ref string) (orchestration.TelegramPeer, error) {
	return withConn(ctx, c, func(cn *conn) (orchestration.TelegramPeer, error) {
		_, peer, err := cn.resolve(ctx, ref)
		return peer, err
	})
}

// History returns messages of one chat, newest first.
func (c *Client) History(ctx context.Context, peerRef string, q orchestration.TelegramHistoryQuery) ([]orchestration.TelegramMessage, error) {
	return withConn(ctx, c, func(cn *conn) ([]orchestration.TelegramMessage, error) { return cn.history(ctx, peerRef, q) })
}

// Messages returns the named messages of one chat in the order of ids.
func (c *Client) Messages(ctx context.Context, peerRef string, ids []int) ([]orchestration.TelegramMessage, error) {
	return withConn(ctx, c, func(cn *conn) ([]orchestration.TelegramMessage, error) { return cn.messages(ctx, peerRef, ids) })
}

// Search finds messages containing query in one chat, or in the personal chats when peerRef is empty; a group or a channel is searched when named.
func (c *Client) Search(ctx context.Context, peerRef, query string, limit int) ([]orchestration.TelegramMessage, error) {
	return withConn(ctx, c, func(cn *conn) ([]orchestration.TelegramMessage, error) {
		return cn.search(ctx, peerRef, query, limit)
	})
}

// Send sends a text message and returns its receipt.
func (c *Client) Send(ctx context.Context, s orchestration.TelegramSend) (orchestration.TelegramSent, error) {
	return withConn(ctx, c, func(cn *conn) (orchestration.TelegramSent, error) { return cn.send(ctx, s) })
}

// SendMedia uploads a file and sends it; it returns its receipt.
func (c *Client) SendMedia(ctx context.Context, m orchestration.TelegramSendMedia) (orchestration.TelegramSent, error) {
	return withConn(ctx, c, func(cn *conn) (orchestration.TelegramSent, error) { return cn.sendMedia(ctx, m) })
}

// Forward copies messages to another chat and returns one receipt per message.
func (c *Client) Forward(ctx context.Context, f orchestration.TelegramForward) ([]orchestration.TelegramSent, error) {
	return withConn(ctx, c, func(cn *conn) ([]orchestration.TelegramSent, error) { return cn.forward(ctx, f) })
}

// React sets an emoji reaction on a message; an empty emoji removes the reaction.
func (c *Client) React(ctx context.Context, peerRef string, msgID int, emoji string) error {
	return withConnErr(ctx, c, func(cn *conn) error { return cn.react(ctx, peerRef, msgID, emoji) })
}

// MarkRead marks the chat read up to maxID.
func (c *Client) MarkRead(ctx context.Context, peerRef string, maxID int) error {
	return withConnErr(ctx, c, func(cn *conn) error { return cn.markRead(ctx, peerRef, maxID) })
}

// Edit replaces the text of a message the account sent.
func (c *Client) Edit(ctx context.Context, peerRef string, msgID int, text string) error {
	return withConnErr(ctx, c, func(cn *conn) error { return cn.edit(ctx, peerRef, msgID, text) })
}

// Delete removes messages; revoke also removes them for the other side where Telegram allows it.
func (c *Client) Delete(ctx context.Context, peerRef string, msgIDs []int, revoke bool) error {
	return withConnErr(ctx, c, func(cn *conn) error { return cn.remove(ctx, peerRef, msgIDs, revoke) })
}

// DownloadMedia saves the media of a message under the host state directory and returns the local path.
func (c *Client) DownloadMedia(ctx context.Context, peerRef string, msgID int) (string, error) {
	return withConn(ctx, c, func(cn *conn) (string, error) { return cn.downloadMedia(ctx, c.mediaDir, peerRef, msgID) })
}

// Prune deletes downloaded media files whose modification time is older than olderThan and returns how many it
// removed. Links and folders are not followed or removed: the walk stays inside the media folder.
func (c *Client) Prune(olderThan time.Duration) (int, error) {
	if c.mediaDir == "" {
		return 0, nil
	}
	root, err := os.OpenRoot(c.mediaDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	defer root.Close() //nolint:errcheck // a read-only walk has nothing to report on close
	cutoff := c.now().Add(-olderThan)
	removed := 0
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, fs.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil || !info.ModTime().Before(cutoff) {
			return nil
		}
		if rmErr := root.Remove(name); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			return rmErr
		}
		removed++
		return nil
	})
	return removed, err
}
