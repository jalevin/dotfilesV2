// tg is the Telegram toolkit for this machine's bot: send messages to Jeff's
// phone, wait for his replies, and run the broker that routes those replies.
//
//	tg notify [-t TITLE] [--force-reply | --button LABEL=data ...] [MESSAGE...]
//	tg await <message_id> [--timeout SECONDS]
//	tg brokerd
//	tg status
//	tg setup
//
// Credentials live in the macOS login Keychain (items telegram-bot-token and
// telegram-chat-id), never on disk. Runtime state lives in
// ~/.local/state/telegram: the getUpdates offset, the broker's lock file, and
// replies/<message_id> files that the broker writes and `tg await` consumes.
// See README.md for the model.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	svcToken = "telegram-bot-token"
	svcChat  = "telegram-chat-id"

	pollTimeout = 25 * time.Second
	// Telegram rejects messages over 4096 characters. The body is cut well
	// below that so the prefix, title, and HTML escaping still fit.
	maxBodyRunes    = 3500
	maxCallbackData = 64

	// Reply and marker files older than this are swept. Telegram itself
	// drops undelivered updates after about a day.
	replyMaxAge   = 24 * time.Hour
	sweepInterval = time.Hour
	// .closed markers outlive replies: a reply to an old question arrives as
	// a fresh update, so the marker is what keeps it from being routed. They
	// hold only a word or two.
	closedMaxAge = 30 * 24 * time.Hour

	// noopData is the callback_data of the "✓ <label>" button that replaces
	// a question's buttons once a tap is routed.
	noopData = "tg:noop"
	// ackReaction must be one of Telegram's allowed reaction emoji.
	ackReaction = "👍"
)

const usageText = `tg — Telegram toolkit for this machine's bot.

Usage:
  tg notify [-t TITLE] [--force-reply | --button "LABEL=data" ...] [MESSAGE...]
  tg await <message_id> [--timeout SECONDS]
  tg brokerd
  tg status
  tg setup

notify   Send a message (body from args, or stdin). With --force-reply or
         --button, print the sent message id for tg await.
await    Block until the broker routes the reply to <message_id>, print it,
         and consume it. Exit 2 on timeout. --timeout 0 (default) waits forever.
brokerd  Run the single poller that routes replies. Only one may run.
status   Report whether the broker is running and how many replies wait.
setup    Store this machine's bot token and your user id in the Keychain.
`

// exitError carries a specific process exit code to main.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func usageErr(format string, a ...any) error {
	return &exitError{code: 2, msg: fmt.Sprintf(format, a...)}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usageText)
		os.Exit(2)
	}
	sub, args := os.Args[1], os.Args[2:]
	if err := run(sub, args); err != nil {
		code := 1
		var ee *exitError
		if errors.As(err, &ee) {
			code = ee.code
		}
		fmt.Fprintf(os.Stderr, "tg %s: %v\n", sub, err)
		os.Exit(code)
	}
}

func run(sub string, args []string) error {
	switch sub {
	case "-h", "--help", "help":
		fmt.Print(usageText)
		return nil
	case "setup":
		return cmdSetup(os.Stdin, os.Stdout)
	case "status":
		return cmdStatus(stateDir(), os.Stdout)
	case "await":
		// The calling agent's shell tool may kill await before --timeout.
		// Catching the signal lets await close the question, so a later reply
		// is refused on the phone instead of acknowledged and never read.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		return cmdAwait(ctx, stateDir(), args, os.Stdout, os.Stderr)
	case "notify", "brokerd":
	default:
		return usageErr("unknown command (see tg --help)")
	}

	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if sub == "notify" {
		return cmdNotify(cfg, args, os.Stdin, os.Stdout)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return cmdBrokerd(ctx, cfg, log.New(os.Stderr, "tg brokerd: ", log.LstdFlags))
}

// ---- configuration -------------------------------------------------------

type config struct {
	token    string
	chatID   string
	apiBase  string
	stateDir string
	host     string
	// transport carries Bot API requests; nil means http.DefaultTransport.
	// Tests substitute an in-process fake so they can run on a fake clock.
	transport http.RoundTripper
}

func stateDir() string {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "telegram")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "telegram")
}

func loadConfig() (config, error) {
	token, err := keychainGet(svcToken)
	if err != nil {
		return config{}, err
	}
	chat, err := keychainGet(svcChat)
	if err != nil {
		return config{}, err
	}
	return config{
		token:    token,
		chatID:   chat,
		apiBase:  "https://api.telegram.org",
		stateDir: stateDir(),
		host:     computerName(),
	}, nil
}

func keychainGet(service string) (string, error) {
	out, err := exec.Command("security", "find-generic-password",
		"-a", os.Getenv("USER"), "-s", service, "-w").Output()
	if err != nil {
		return "", fmt.Errorf("no '%s' in Keychain — run tg setup", service)
	}
	return strings.TrimSpace(string(out)), nil
}

func keychainSet(service, value string) error {
	cmd := exec.Command("security", "add-generic-password",
		"-a", os.Getenv("USER"), "-s", service, "-w", value, "-U", "-A")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("store %s in Keychain: %v: %s", service, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func computerName() string {
	if out, err := exec.Command("scutil", "--get", "ComputerName").Output(); err == nil {
		if name := strings.TrimSpace(string(out)); name != "" {
			return name
		}
	}
	h, _ := os.Hostname()
	name, _, _ := strings.Cut(h, ".")
	return name
}

// allowedUserID parses the stored chat id as the only Telegram user whose
// replies are routed. It fails closed: a missing or malformed id must never
// turn into "allow everyone".
func allowedUserID(chatID string) (int64, error) {
	id, err := strconv.ParseInt(chatID, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("stored '%s' is empty or not a positive number — re-run tg setup", svcChat)
	}
	return id, nil
}

// ---- Bot API client ------------------------------------------------------

type client struct {
	base string // apiBase + "/bot" + token
	http *http.Client
}

func newClient(cfg config) *client {
	return &client{
		base: cfg.apiBase + "/bot" + cfg.token,
		http: &http.Client{Timeout: pollTimeout + 15*time.Second, Transport: cfg.transport},
	}
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	Description string          `json:"description"`
	ErrorCode   int             `json:"error_code"`
}

// call invokes a Bot API method. Errors name the method and Telegram's
// description but never include the request URL, which embeds the token.
func (c *client) call(ctx context.Context, method string, params url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/"+method,
		strings.NewReader(params.Encode()))
	if err != nil {
		return fmt.Errorf("%s: build request failed", method)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("%s: %w", method, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("%s: read response: %w", method, err)
	}
	var r apiResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("%s: HTTP %d with non-JSON body", method, resp.StatusCode)
	}
	if !r.OK {
		return &apiError{method: method, code: r.ErrorCode, desc: r.Description}
	}
	if out != nil {
		if err := json.Unmarshal(r.Result, out); err != nil {
			return fmt.Errorf("%s: decode result: %w", method, err)
		}
	}
	return nil
}

type apiError struct {
	method string
	code   int
	desc   string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s: Telegram error %d: %s", e.method, e.code, e.desc)
}

type user struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

type chat struct {
	ID int64 `json:"id"`
}

type inlineMarkup struct {
	InlineKeyboard [][]button `json:"inline_keyboard"`
}

type message struct {
	MessageID      int64         `json:"message_id"`
	From           *user         `json:"from"`
	Chat           *chat         `json:"chat"`
	Text           string        `json:"text"`
	ReplyToMessage *message      `json:"reply_to_message"`
	ReplyMarkup    *inlineMarkup `json:"reply_markup"`
}

type callbackQuery struct {
	ID      string   `json:"id"`
	From    user     `json:"from"`
	Message *message `json:"message"`
	Data    string   `json:"data"`
}

type update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *message       `json:"message"`
	CallbackQuery *callbackQuery `json:"callback_query"`
}

// ---- notify --------------------------------------------------------------

type button struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// formatText builds the HTML message: a bold [host] prefix, an optional bold
// title, then the escaped body on the next line.
func formatText(host, title, body string) string {
	if r := []rune(body); len(r) > maxBodyRunes {
		body = string(r[:maxBodyRunes]) + "\n… (truncated)"
	}
	text := "<b>[" + htmlEscaper.Replace(host) + "]</b>"
	if title != "" {
		text += " <b>" + htmlEscaper.Replace(title) + "</b>"
	}
	return text + "\n" + htmlEscaper.Replace(body)
}

// parseButton splits "LABEL=data" at the first '='. Without '=', the label
// doubles as the data.
func parseButton(spec string) (button, error) {
	label, data, ok := strings.Cut(spec, "=")
	if !ok {
		data = label
	}
	if label == "" || data == "" {
		return button{}, usageErr("--button needs LABEL=data, got %q", spec)
	}
	if len(data) > maxCallbackData {
		return button{}, usageErr("--button data %q is over Telegram's %d-byte limit", data, maxCallbackData)
	}
	return button{Text: label, CallbackData: data}, nil
}

func cmdNotify(cfg config, args []string, stdin io.Reader, stdout io.Writer) error {
	var title string
	var forceReply bool
	var buttons []button
	for len(args) > 0 {
		a := args[0]
		if a == "--" {
			args = args[1:]
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		switch a {
		case "-h", "--help":
			fmt.Fprint(stdout, usageText)
			return nil
		case "-t", "--force-reply", "--button":
		default:
			return usageErr("unknown option %s", a)
		}
		if a == "--force-reply" {
			forceReply = true
			args = args[1:]
			continue
		}
		if len(args) < 2 {
			return usageErr("%s needs a value", a)
		}
		if a == "-t" {
			title = args[1]
		} else {
			b, err := parseButton(args[1])
			if err != nil {
				return err
			}
			buttons = append(buttons, b)
		}
		args = args[2:]
	}
	if forceReply && len(buttons) > 0 {
		return usageErr("--force-reply and --button are mutually exclusive")
	}

	var body string
	if len(args) > 0 {
		body = strings.Join(args, " ")
	} else {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
		body = string(b)
	}
	if strings.TrimSpace(body) == "" {
		return errors.New("empty message")
	}

	params := url.Values{
		"chat_id":    {cfg.chatID},
		"parse_mode": {"HTML"},
		"text":       {formatText(cfg.host, title, body)},
	}
	switch {
	case len(buttons) > 0:
		markup, _ := json.Marshal(map[string]any{"inline_keyboard": [][]button{buttons}})
		params.Set("reply_markup", string(markup))
	case forceReply:
		params.Set("reply_markup", `{"force_reply":true,"input_field_placeholder":"reply to this"}`)
	}

	var sent message
	if err := newClient(cfg).call(context.Background(), "sendMessage", params, &sent); err != nil {
		return fmt.Errorf("send failed: %w", err)
	}
	if forceReply || len(buttons) > 0 {
		if err := markPending(replyDir(cfg.stateDir), sent.MessageID); err != nil {
			fmt.Fprintf(os.Stderr, "tg notify: warning — could not mark %d as waiting: %v\n", sent.MessageID, err)
		}
		fmt.Fprintln(stdout, sent.MessageID)
	}
	return nil
}

// ---- question markers ----------------------------------------------------
//
// Next to replies/<id>, a question can have two marker files:
//
//	<id>.pending  written by tg notify: someone will tg await this id
//	<id>.closed   written by tg await when it finishes; holds "answered" or
//	              "timed out"
//
// The broker refuses a reply only when .closed exists. A question with no
// marker at all is still routed, so a missing marker never loses a reply.

func markerPath(dir string, id int64, kind string) string {
	return filepath.Join(dir, strconv.FormatInt(id, 10)+"."+kind)
}

func markPending(dir string, id int64) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(markerPath(dir, id, "pending"), nil, 0o600)
}

func closeQuestion(dir string, id int64, reason string) {
	os.Remove(markerPath(dir, id, "pending"))
	os.WriteFile(markerPath(dir, id, "closed"), []byte(reason), 0o600)
}

// closedReason returns why a question no longer takes replies, or "" if it
// still does.
func closedReason(dir string, id int64) string {
	b, err := os.ReadFile(markerPath(dir, id, "closed"))
	if err != nil {
		return ""
	}
	if r := strings.TrimSpace(string(b)); r != "" {
		return r
	}
	return "closed"
}

// sweep deletes reply, marker, and temp files older than maxAge, except
// .closed markers, which are kept for closedMaxAge.
func sweep(dir string, maxAge time.Duration, now time.Time) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || info.IsDir() {
			continue
		}
		limit := maxAge
		if strings.HasSuffix(e.Name(), ".closed") {
			limit = max(maxAge, closedMaxAge)
		}
		if now.Sub(info.ModTime()) <= limit {
			continue
		}
		if os.Remove(filepath.Join(dir, e.Name())) == nil {
			removed++
		}
	}
	return removed, nil
}

// ---- await ---------------------------------------------------------------

func replyDir(state string) string { return filepath.Join(state, "replies") }
func lockPath(state string) string { return filepath.Join(state, "brokerd.pid") }

// awaitPoll is how often tg await checks for its reply file.
const awaitPoll = 500 * time.Millisecond

// cmdAwait waits for the reply to one question. Cancelling ctx (a signal)
// ends the wait like a timeout: the question is closed and the exit code is 2.
func cmdAwait(ctx context.Context, state string, args []string, stdout, stderr io.Writer) error {
	var id int64
	var timeout time.Duration
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-h" || a == "--help":
			fmt.Fprint(stdout, usageText)
			return nil
		case a == "--timeout":
			if i+1 >= len(args) {
				return usageErr("--timeout needs a value")
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 0 {
				return usageErr("--timeout must be a whole number of seconds")
			}
			timeout = time.Duration(n) * time.Second
		case strings.HasPrefix(a, "-"):
			return usageErr("unknown option %s", a)
		default:
			n, err := strconv.ParseInt(a, 10, 64)
			if err != nil || n <= 0 {
				return usageErr("need a numeric <message_id>")
			}
			id = n
		}
	}
	if id == 0 {
		return usageErr("need a numeric <message_id>")
	}

	if _, ok := brokerRunning(lockPath(state)); !ok {
		fmt.Fprintln(stderr, "tg await: warning — the broker is not running (Jeff starts it by hand)")
	}

	dir := replyDir(state)
	path := filepath.Join(dir, strconv.FormatInt(id, 10))
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	for {
		payload, err := os.ReadFile(path)
		if err == nil {
			if _, err := stdout.Write(payload); err != nil {
				return err
			}
			os.Remove(path)
			closeQuestion(dir, id, "answered")
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			closeQuestion(dir, id, "timed out")
			return &exitError{code: 2, msg: fmt.Sprintf("timed out after %s waiting for reply to %d", timeout, id)}
		}
		select {
		case <-ctx.Done():
			closeQuestion(dir, id, "timed out")
			return &exitError{code: 2, msg: fmt.Sprintf("stopped waiting for reply to %d", id)}
		case <-time.After(awaitPoll):
		}
	}
}

// ---- broker lock ---------------------------------------------------------

type alreadyRunningError struct{ pid int }

func (e *alreadyRunningError) Error() string {
	if e.pid > 0 {
		return fmt.Sprintf("already running (pid %d)", e.pid)
	}
	return "already running"
}

// acquireLock takes an exclusive flock on the broker's pid file and writes
// this process's pid into it. The kernel drops the lock when the process
// exits, however it exits, so a leftover file never blocks a restart.
func acquireLock(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, &alreadyRunningError{pid: readPID(path)}
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	if err := f.Truncate(0); err == nil {
		f.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0)
	}
	return f, nil
}

// brokerRunning reports whether some process holds the broker lock. It
// probes with a non-blocking shared lock, which fails only while the broker's
// exclusive lock is held.
func brokerRunning(path string) (int, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return readPID(path), errors.Is(err, syscall.EWOULDBLOCK)
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return 0, false
}

func readPID(path string) int {
	b, _ := os.ReadFile(path)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid
}

// ---- broker --------------------------------------------------------------

type broker struct {
	c       *client
	allowed int64
	state   string
	log     *log.Logger
}

// Backoff limits for getUpdates failures. The wait doubles from backoffMin
// up to backoffMax and resets after a successful poll.
const (
	backoffMin = 3 * time.Second
	backoffMax = 60 * time.Second
)

func cmdBrokerd(ctx context.Context, cfg config, logger *log.Logger) error {
	allowed, err := allowedUserID(cfg.chatID)
	if err != nil {
		return err
	}
	lock, err := acquireLock(lockPath(cfg.stateDir))
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := os.MkdirAll(replyDir(cfg.stateDir), 0o755); err != nil {
		return err
	}

	b := &broker{c: newClient(cfg), allowed: allowed, state: cfg.stateDir, log: logger}
	logger.Printf("listening for replies from user %d (pid %d)", allowed, os.Getpid())
	b.sweep(time.Now())
	b.loop(ctx)
	logger.Printf("stopped")
	return nil
}

func (b *broker) loop(ctx context.Context) {
	offset := b.loadOffset()
	wait := backoffMin
	lastSweep := time.Now()
	for ctx.Err() == nil {
		if now := time.Now(); now.Sub(lastSweep) >= sweepInterval {
			b.sweep(now)
			lastSweep = now
		}
		params := url.Values{
			"timeout":         {strconv.Itoa(int(pollTimeout / time.Second))},
			"allowed_updates": {`["message","callback_query"]`},
		}
		if offset > 0 {
			params.Set("offset", strconv.FormatInt(offset, 10))
		}
		var updates []update
		if err := b.c.call(ctx, "getUpdates", params, &updates); err != nil {
			if ctx.Err() != nil {
				return
			}
			b.log.Printf("poll failed: %v%s; retrying in %s", err, conflictHint(err), wait)
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = min(wait*2, backoffMax)
			continue
		}
		wait = backoffMin
		for _, u := range updates {
			// Acknowledge every update, routed or not, so a bad one can't
			// wedge the queue.
			offset = u.UpdateID + 1
			b.saveOffset(offset)
			b.handle(ctx, u)
		}
	}
}

func conflictHint(err error) string {
	var ae *apiError
	if errors.As(err, &ae) && ae.code == http.StatusConflict {
		return " (another process is polling this bot)"
	}
	return ""
}

func (b *broker) sweep(now time.Time) {
	n, err := sweep(replyDir(b.state), replyMaxAge, now)
	if err != nil {
		b.log.Printf("sweep failed: %v", err)
	} else if n > 0 {
		b.log.Printf("swept %d reply files older than %s", n, replyMaxAge)
	}
}

func (b *broker) handle(ctx context.Context, u update) {
	switch {
	case u.CallbackQuery != nil:
		b.handleTap(ctx, u.UpdateID, u.CallbackQuery)
	case u.Message != nil:
		b.handleMessage(ctx, u.UpdateID, u.Message)
	default:
		b.log.Printf("drop update %d: unsupported update type", u.UpdateID)
	}
}

func (b *broker) handleTap(ctx context.Context, updateID int64, q *callbackQuery) {
	if q.From.ID != b.allowed {
		b.log.Printf("drop update %d: button tap from unknown user %d", updateID, q.From.ID)
		return
	}
	if q.Data == noopData {
		b.answerTap(ctx, q.ID, "Already received")
		return
	}
	if q.Message == nil {
		b.answerTap(ctx, q.ID, "Not routed: the question is too old")
		b.log.Printf("drop update %d: button tap without its message", updateID)
		return
	}
	id := q.Message.MessageID
	if reason := closedReason(replyDir(b.state), id); reason != "" {
		b.answerTap(ctx, q.ID, "Not routed: that question "+closedPhrase(reason))
		b.setButtons(ctx, q.Message, nil)
		b.log.Printf("drop update %d: button tap on %d, which %s", updateID, id, closedPhrase(reason))
		return
	}
	if !b.route(id, q.Data, "button tap") {
		b.answerTap(ctx, q.ID, "Routing failed — see the broker log")
		return
	}
	label := buttonLabel(q.Message, q.Data)
	b.answerTap(ctx, q.ID, "Received: "+label)
	b.setButtons(ctx, q.Message, []button{{Text: "✓ " + label, CallbackData: noopData}})
}

// closedPhrase turns a .closed reason ("answered", "timed out") into a
// phrase that completes "that question ...".
func closedPhrase(reason string) string {
	switch reason {
	case "answered":
		return "was already answered"
	case "timed out":
		return "already timed out"
	}
	return "is already " + reason
}

// buttonLabel finds the label of the tapped button, falling back to its data.
func buttonLabel(m *message, data string) string {
	if m.ReplyMarkup != nil {
		for _, row := range m.ReplyMarkup.InlineKeyboard {
			for _, btn := range row {
				if btn.CallbackData == data {
					return btn.Text
				}
			}
		}
	}
	return data
}

func (b *broker) answerTap(ctx context.Context, callbackID, text string) {
	if err := b.c.call(ctx, "answerCallbackQuery", url.Values{
		"callback_query_id": {callbackID},
		"text":              {text},
	}, nil); err != nil {
		b.log.Printf("ack button tap failed: %v", err)
	}
}

// setButtons replaces a message's inline keyboard; nil removes it.
func (b *broker) setButtons(ctx context.Context, m *message, row []button) {
	keyboard := [][]button{}
	if row != nil {
		keyboard = [][]button{row}
	}
	markup, _ := json.Marshal(inlineMarkup{InlineKeyboard: keyboard})
	if err := b.c.call(ctx, "editMessageReplyMarkup", url.Values{
		"chat_id":      {strconv.FormatInt(b.chatOf(m), 10)},
		"message_id":   {strconv.FormatInt(m.MessageID, 10)},
		"reply_markup": {string(markup)},
	}, nil); err != nil {
		b.log.Printf("update buttons on %d failed: %v", m.MessageID, err)
	}
}

// chatOf returns the chat a message lives in. The bot only talks to one user,
// whose private chat id equals their user id.
func (b *broker) chatOf(m *message) int64 {
	if m.Chat != nil {
		return m.Chat.ID
	}
	return b.allowed
}

// hint answers a message that could not be routed, as a reply to it.
func (b *broker) hint(ctx context.Context, m *message, text string) {
	if err := b.c.call(ctx, "sendMessage", url.Values{
		"chat_id":             {strconv.FormatInt(b.chatOf(m), 10)},
		"text":                {text},
		"reply_to_message_id": {strconv.FormatInt(m.MessageID, 10)},
	}, nil); err != nil {
		b.log.Printf("send hint failed: %v", err)
	}
}

func (b *broker) react(ctx context.Context, m *message) {
	reaction, _ := json.Marshal([]map[string]string{{"type": "emoji", "emoji": ackReaction}})
	if err := b.c.call(ctx, "setMessageReaction", url.Values{
		"chat_id":    {strconv.FormatInt(b.chatOf(m), 10)},
		"message_id": {strconv.FormatInt(m.MessageID, 10)},
		"reaction":   {string(reaction)},
	}, nil); err != nil {
		b.log.Printf("react to %d failed: %v", m.MessageID, err)
	}
}

func (b *broker) handleMessage(ctx context.Context, updateID int64, m *message) {
	if m.From == nil || m.From.ID != b.allowed {
		var from int64
		if m.From != nil {
			from = m.From.ID
		}
		b.log.Printf("drop update %d: message from unknown user %d", updateID, from)
		return
	}
	if m.ReplyToMessage == nil {
		b.hint(ctx, m, "Not routed: swipe-reply to a specific question (or tap its buttons) so I know which session it's for.")
		b.log.Printf("drop update %d: plain message, not a reply to a question", updateID)
		return
	}
	id := m.ReplyToMessage.MessageID
	if m.Text == "" {
		b.hint(ctx, m, "Not routed: only text replies are supported.")
		b.log.Printf("drop update %d: reply to %d has no text", updateID, id)
		return
	}
	if reason := closedReason(replyDir(b.state), id); reason != "" {
		b.hint(ctx, m, "Not routed: that question "+closedPhrase(reason)+".")
		b.log.Printf("drop update %d: reply to %d, which %s", updateID, id, closedPhrase(reason))
		return
	}
	if b.route(id, m.Text, "reply") {
		b.react(ctx, m)
	}
}

// route atomically drops a reply payload where tg await <id> will find it.
// The payload itself is never logged.
func (b *broker) route(id int64, payload, kind string) bool {
	if err := writeReply(replyDir(b.state), id, payload); err != nil {
		b.log.Printf("route %s to %d failed: %v", kind, id, err)
		return false
	}
	b.log.Printf("routed %s to %d (%d bytes)", kind, id, len(payload))
	return true
}

func writeReply(dir string, id int64, payload string) error {
	tmp, err := os.CreateTemp(dir, ".tmp.")
	if err != nil {
		return err
	}
	_, werr := tmp.WriteString(payload)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, strconv.FormatInt(id, 10)))
}

func (b *broker) loadOffset() int64 {
	data, err := os.ReadFile(filepath.Join(b.state, "offset"))
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	return n
}

func (b *broker) saveOffset(n int64) {
	if err := os.WriteFile(filepath.Join(b.state, "offset"), []byte(strconv.FormatInt(n, 10)), 0o644); err != nil {
		b.log.Printf("save offset failed: %v", err)
	}
}

// ---- status --------------------------------------------------------------

func cmdStatus(state string, stdout io.Writer) error {
	if pid, ok := brokerRunning(lockPath(state)); ok {
		fmt.Fprintf(stdout, "broker: running (pid %d)\n", pid)
	} else {
		fmt.Fprintln(stdout, "broker: not running (Jeff starts it by hand)")
	}
	entries, err := os.ReadDir(replyDir(state))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var waiting, unclaimed, stale int
	now := time.Now()
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		limit := replyMaxAge
		if strings.HasSuffix(name, ".closed") {
			limit = closedMaxAge
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > limit {
			stale++
		}
		switch {
		case strings.HasSuffix(name, ".pending"):
			waiting++
		case !strings.Contains(name, "."):
			unclaimed++
		}
	}
	fmt.Fprintf(stdout, "questions waiting for a reply: %d\n", waiting)
	fmt.Fprintf(stdout, "replies not yet claimed: %d\n", unclaimed)
	if stale > 0 {
		fmt.Fprintf(stdout, "files due for sweeping by the broker: %d\n", stale)
	}
	return nil
}

// ---- setup ---------------------------------------------------------------

func cmdSetup(stdin io.Reader, stdout io.Writer) error {
	in := bufio.NewReader(stdin)

	fmt.Fprint(stdout, "Bot token (from @BotFather): ")
	token, err := readSecret(in)
	fmt.Fprintln(stdout)
	if err != nil {
		return err
	}
	if token == "" {
		return errors.New("no token entered")
	}
	cfg := config{token: token, apiBase: "https://api.telegram.org", stateDir: stateDir(), host: computerName()}
	var me user
	if err := newClient(cfg).call(context.Background(), "getMe", url.Values{}, &me); err != nil {
		return fmt.Errorf("Telegram rejected the token: %w", err)
	}
	fmt.Fprintf(stdout, "Token valid for bot: @%s\n", me.Username)

	fmt.Fprint(stdout, "Your Telegram numeric user id (chat_id): ")
	chat, err := in.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	chat = strings.TrimSpace(chat)
	if _, err := strconv.ParseInt(chat, 10, 64); err != nil {
		return errors.New("chat_id should be numeric")
	}

	if err := keychainSet(svcToken, token); err != nil {
		return err
	}
	if err := keychainSet(svcChat, chat); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Stored in login Keychain: %s, %s\n", svcToken, svcChat)

	cfg.chatID = chat
	fmt.Fprintln(stdout, "Sending a test message…")
	if err := cmdNotify(cfg, []string{"tg setup complete — this machine can now message you."}, nil, io.Discard); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Sent — check Telegram.")
	return nil
}

// readSecret reads one line with terminal echo turned off when stdin is a
// terminal.
func readSecret(in *bufio.Reader) (string, error) {
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		stty := func(arg string) {
			cmd := exec.Command("stty", arg)
			cmd.Stdin = os.Stdin
			cmd.Run()
		}
		stty("-echo")
		defer stty("echo")
	}
	line, err := in.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSpace(line), nil
}
