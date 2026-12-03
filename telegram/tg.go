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
		return cmdAwait(stateDir(), args, os.Stdout, os.Stderr)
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
		http: &http.Client{Timeout: pollTimeout + 15*time.Second},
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

type message struct {
	MessageID      int64    `json:"message_id"`
	From           *user    `json:"from"`
	Text           string   `json:"text"`
	ReplyToMessage *message `json:"reply_to_message"`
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
		fmt.Fprintln(stdout, sent.MessageID)
	}
	return nil
}

// ---- await ---------------------------------------------------------------

func replyDir(state string) string { return filepath.Join(state, "replies") }
func lockPath(state string) string { return filepath.Join(state, "brokerd.pid") }

// awaitPoll is how often tg await checks for its reply file.
var awaitPoll = 500 * time.Millisecond

func cmdAwait(state string, args []string, stdout, stderr io.Writer) error {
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
		fmt.Fprintln(stderr, "tg await: warning — the broker is not running (start it with tg brokerd)")
	}

	path := filepath.Join(replyDir(state), strconv.FormatInt(id, 10))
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
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return &exitError{code: 2, msg: fmt.Sprintf("timed out after %s waiting for reply to %d", timeout, id)}
		}
		time.Sleep(awaitPoll)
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

// backoff limits for getUpdates failures; variables so tests can shrink them.
var (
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
	b.loop(ctx)
	logger.Printf("stopped")
	return nil
}

func (b *broker) loop(ctx context.Context) {
	offset := b.loadOffset()
	wait := backoffMin
	for ctx.Err() == nil {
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

func (b *broker) handle(ctx context.Context, u update) {
	switch {
	case u.CallbackQuery != nil:
		q := u.CallbackQuery
		if q.From.ID != b.allowed {
			b.log.Printf("drop update %d: button tap from unknown user %d", u.UpdateID, q.From.ID)
			return
		}
		if err := b.c.call(ctx, "answerCallbackQuery", url.Values{"callback_query_id": {q.ID}}, nil); err != nil {
			b.log.Printf("ack button tap failed: %v", err)
		}
		if q.Message == nil {
			b.log.Printf("drop update %d: button tap without its message", u.UpdateID)
			return
		}
		b.route(q.Message.MessageID, q.Data, "button tap")

	case u.Message != nil:
		m := u.Message
		if m.From == nil || m.From.ID != b.allowed {
			var from int64
			if m.From != nil {
				from = m.From.ID
			}
			b.log.Printf("drop update %d: message from unknown user %d", u.UpdateID, from)
			return
		}
		if m.ReplyToMessage == nil {
			b.log.Printf("drop update %d: plain message, not a reply to a question", u.UpdateID)
			return
		}
		if m.Text == "" {
			b.log.Printf("drop update %d: reply to %d has no text", u.UpdateID, m.ReplyToMessage.MessageID)
			return
		}
		b.route(m.ReplyToMessage.MessageID, m.Text, "reply")

	default:
		b.log.Printf("drop update %d: unsupported update type", u.UpdateID)
	}
}

// route atomically drops a reply payload where tg await <id> will find it.
// The payload itself is never logged.
func (b *broker) route(id int64, payload, kind string) {
	if err := writeReply(replyDir(b.state), id, payload); err != nil {
		b.log.Printf("route %s to %d failed: %v", kind, id, err)
		return
	}
	b.log.Printf("routed %s to %d (%d bytes)", kind, id, len(payload))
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
		fmt.Fprintln(stdout, "broker: not running (start it with tg brokerd)")
	}
	entries, err := os.ReadDir(replyDir(state))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	waiting := 0
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			waiting++
		}
	}
	fmt.Fprintf(stdout, "unclaimed replies: %d\n", waiting)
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
