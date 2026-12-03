package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const testToken = "123456:TEST-not-a-real-token"

// fakeAPI is an in-process stand-in for api.telegram.org, plugged in as the
// client's http.RoundTripper. Running in-process, with no sockets, lets the
// broker tests run inside a synctest bubble on a fake clock.
//
// Each method answers from a queue of canned responses. An exhausted
// getUpdates queue behaves like an idle long poll: it answers with no updates
// after pollTimeout, or fails when the request is cancelled.
type fakeAPI struct {
	mu      sync.Mutex
	calls   []fakeCall
	results map[string][]string // method -> queued raw JSON responses
	err     error               // if set, every request fails with it
}

type fakeCall struct {
	method string
	params url.Values
	at     time.Time
}

func newFakeAPI(t *testing.T) *fakeAPI {
	return &fakeAPI{results: map[string][]string{}}
}

func (f *fakeAPI) queue(method, rawResponse string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[method] = append(f.results[method], rawResponse)
}

func (f *fakeAPI) RoundTrip(req *http.Request) (*http.Response, error) {
	if f.err != nil {
		return nil, f.err
	}
	rec := httptest.NewRecorder()
	f.serve(rec, req)
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	return rec.Result(), nil
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	prefix := "/bot" + testToken + "/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"ok":false,"error_code":401,"description":"Unauthorized"}`)
		return
	}
	method := strings.TrimPrefix(r.URL.Path, prefix)
	r.ParseForm()

	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{method: method, params: r.PostForm, at: time.Now()})
	var resp string
	if q := f.results[method]; len(q) > 0 {
		resp, f.results[method] = q[0], q[1:]
	}
	f.mu.Unlock()

	if resp == "" {
		if method == "getUpdates" {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(pollTimeout):
			}
		}
		resp = `{"ok":true,"result":[]}`
		if method == "sendMessage" {
			resp = `{"ok":true,"result":{"message_id":1}}`
		}
	}
	var probe apiResponse
	json.Unmarshal([]byte(resp), &probe)
	if !probe.OK && probe.ErrorCode != 0 {
		w.WriteHeader(probe.ErrorCode)
	}
	io.WriteString(w, resp)
}

func (f *fakeAPI) callsTo(method string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

func testConfig(t *testing.T, f *fakeAPI) config {
	return config{
		token:     testToken,
		chatID:    "42",
		apiBase:   "https://api.telegram.invalid",
		stateDir:  t.TempDir(),
		host:      "Test<Mac>",
		transport: f,
	}
}

func TestFormatTextEscapesAndPrefixes(t *testing.T) {
	got := formatText("Jeff's <Mac>", "a & b", "x < y > z")
	want := "<b>[Jeff's &lt;Mac&gt;]</b> <b>a &amp; b</b>\nx &lt; y &gt; z"
	if got != want {
		t.Fatalf("formatText =\n%q\nwant\n%q", got, want)
	}
	if got := formatText("h", "", "body"); got != "<b>[h]</b>\nbody" {
		t.Fatalf("no title: got %q", got)
	}
}

func TestFormatTextTruncatesLongBodies(t *testing.T) {
	got := formatText("h", "", strings.Repeat("é", maxBodyRunes+100))
	if !strings.HasSuffix(got, "… (truncated)") {
		t.Fatalf("long body not marked truncated: ...%q", got[len(got)-30:])
	}
	if n := len([]rune(got)); n > 4096 {
		t.Fatalf("formatted text is %d runes, over Telegram's 4096 limit", n)
	}
}

func TestParseButton(t *testing.T) {
	cases := []struct {
		spec, label, data string
		wantErr           bool
	}{
		{spec: "Yes=yes", label: "Yes", data: "yes"},
		{spec: "a=b=c", label: "a", data: "b=c"},
		{spec: "solo", label: "solo", data: "solo"},
		{spec: "=x", wantErr: true},
		{spec: "x=", wantErr: true},
		{spec: "big=" + strings.Repeat("d", maxCallbackData+1), wantErr: true},
	}
	for _, c := range cases {
		b, err := parseButton(c.spec)
		if c.wantErr {
			if err == nil {
				t.Errorf("parseButton(%q): want error, got %+v", c.spec, b)
			}
			continue
		}
		if err != nil || b.Text != c.label || b.CallbackData != c.data {
			t.Errorf("parseButton(%q) = %+v, %v; want %s/%s", c.spec, b, err, c.label, c.data)
		}
	}
}

func TestNotifyButtonsPrintMessageID(t *testing.T) {
	f := newFakeAPI(t)
	f.queue("sendMessage", `{"ok":true,"result":{"message_id":77}}`)
	var out bytes.Buffer
	err := cmdNotify(testConfig(t, f), []string{"-t", "approve?", "--button", "Yes=yes", "--button", "No=no", "Deploy", "prod?"}, nil, &out)
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != "77\n" {
		t.Fatalf("stdout = %q, want message id", out.String())
	}
	p := f.callsTo("sendMessage")[0].params
	if p.Get("chat_id") != "42" || p.Get("parse_mode") != "HTML" {
		t.Fatalf("unexpected params: %v", p)
	}
	if want := "<b>[Test&lt;Mac&gt;]</b> <b>approve?</b>\nDeploy prod?"; p.Get("text") != want {
		t.Fatalf("text = %q, want %q", p.Get("text"), want)
	}
	if want := `{"inline_keyboard":[[{"text":"Yes","callback_data":"yes"},{"text":"No","callback_data":"no"}]]}`; p.Get("reply_markup") != want {
		t.Fatalf("reply_markup = %s", p.Get("reply_markup"))
	}
}

func TestNotifyPlainMessageFromStdinPrintsNothing(t *testing.T) {
	f := newFakeAPI(t)
	var out bytes.Buffer
	if err := cmdNotify(testConfig(t, f), nil, strings.NewReader("build log\n"), &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("plain notify printed %q", out.String())
	}
	p := f.callsTo("sendMessage")[0].params
	if p.Get("reply_markup") != "" || !strings.HasSuffix(p.Get("text"), "\nbuild log\n") {
		t.Fatalf("unexpected params: %v", p)
	}
}

func TestNotifyForceReply(t *testing.T) {
	f := newFakeAPI(t)
	f.queue("sendMessage", `{"ok":true,"result":{"message_id":9}}`)
	var out bytes.Buffer
	if err := cmdNotify(testConfig(t, f), []string{"--force-reply", "Which region?"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "9\n" {
		t.Fatalf("stdout = %q", out.String())
	}
	if !strings.Contains(f.callsTo("sendMessage")[0].params.Get("reply_markup"), `"force_reply":true`) {
		t.Fatal("force_reply markup missing")
	}
}

func TestNotifyRejectsBadUsage(t *testing.T) {
	f := newFakeAPI(t)
	cfg := testConfig(t, f)
	for _, args := range [][]string{
		{"--force-reply", "--button", "a=b", "msg"},
		{"--bogus", "msg"},
		{"-t"},
	} {
		err := cmdNotify(cfg, args, nil, io.Discard)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 2 {
			t.Errorf("cmdNotify(%q) = %v, want usage error", args, err)
		}
	}
	if err := cmdNotify(cfg, nil, strings.NewReader("  \n"), io.Discard); err == nil {
		t.Error("empty message: want error")
	}
	if len(f.callsTo("sendMessage")) != 0 {
		t.Error("bad usage must not send anything")
	}
}

func TestNotifyReportsTelegramError(t *testing.T) {
	f := newFakeAPI(t)
	f.queue("sendMessage", `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`)
	err := cmdNotify(testConfig(t, f), []string{"hi"}, nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "chat not found") {
		t.Fatalf("err = %v, want Telegram's description", err)
	}
}

// net/http wraps a transport failure in a *url.Error that includes the
// request URL, and the URL carries the bot token. Errors must never leak it
// into logs or stderr.
func TestClientErrorsNeverContainToken(t *testing.T) {
	f := newFakeAPI(t)
	cfg := testConfig(t, f)
	f.err = errors.New("dial tcp: connection refused")
	err := newClient(cfg).call(context.Background(), "getMe", url.Values{}, nil)
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("err = %v, want the transport failure", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("error leaks token: %v", err)
	}
}

func TestAwaitReturnsAndConsumesReply(t *testing.T) {
	state := t.TempDir()
	os.MkdirAll(replyDir(state), 0o755)
	if err := writeReply(replyDir(state), 5, "pong"); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if err := cmdAwait(context.Background(), state, []string{"5", "--timeout", "1"}, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	if out.String() != "pong" {
		t.Fatalf("stdout = %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(replyDir(state), "5")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reply file not consumed")
	}
	if !strings.Contains(stderr.String(), "not running") {
		t.Fatalf("want broker-not-running warning, got %q", stderr.String())
	}
}

func TestAwaitTimesOutWithExitCode2(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := cmdAwait(context.Background(), t.TempDir(), []string{"5", "--timeout", "30"}, io.Discard, io.Discard)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 2 || !strings.Contains(ee.msg, "timed out after 30s") {
			t.Fatalf("err = %v, want timeout with exit 2", err)
		}
	})
}

// An agent's shell tool can kill tg await before its own --timeout. The
// question must still be closed, so a later reply is refused on the phone
// instead of acknowledged and never read.
func TestAwaitClosesQuestionWhenCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state := t.TempDir()
		dir := replyDir(state)
		markPending(dir, 3)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error)
		go func() { done <- cmdAwait(ctx, state, []string{"3", "--timeout", "300"}, io.Discard, io.Discard) }()
		time.Sleep(10 * time.Second)
		cancel()
		err := <-done
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 2 || !strings.Contains(ee.msg, "stopped waiting") {
			t.Fatalf("err = %v, want stopped waiting with exit 2", err)
		}
		if got := closedReason(dir, 3); got != "timed out" {
			t.Fatalf("closedReason = %q, want timed out", got)
		}
		if fileExists(markerPath(dir, 3, "pending")) {
			t.Fatal("still marked pending")
		}
	})
}

func TestAwaitRejectsBadArgs(t *testing.T) {
	for _, args := range [][]string{nil, {"abc"}, {"5", "--timeout", "-1"}, {"5", "--timeout"}, {"--x"}} {
		err := cmdAwait(context.Background(), t.TempDir(), args, io.Discard, io.Discard)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 2 {
			t.Errorf("cmdAwait(%q) = %v, want usage error", args, err)
		}
	}
}

func TestLockAllowsOnlyOneBroker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "brokerd.pid")
	if _, ok := brokerRunning(path); ok {
		t.Fatal("no lock file yet, but broker reported running")
	}
	f, err := acquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, ok := brokerRunning(path)
	if !ok || pid != os.Getpid() {
		t.Fatalf("brokerRunning = %d, %v; want our pid", pid, ok)
	}
	_, err = acquireLock(path)
	var are *alreadyRunningError
	if !errors.As(err, &are) || are.pid != os.Getpid() {
		t.Fatalf("second acquireLock = %v, want already running with our pid", err)
	}
	f.Close()
	if _, ok := brokerRunning(path); ok {
		t.Fatal("lock released, but broker still reported running")
	}
	f2, err := acquireLock(path)
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	f2.Close()
}

func TestAllowedUserIDFailsClosed(t *testing.T) {
	for _, bad := range []string{"", "abc", "-5", "0", "12x"} {
		if _, err := allowedUserID(bad); err == nil {
			t.Errorf("allowedUserID(%q): want error", bad)
		}
	}
	if id, err := allowedUserID("42"); err != nil || id != 42 {
		t.Errorf("allowedUserID(42) = %d, %v", id, err)
	}
}

// runBroker starts the broker and waits until it is idle (every goroutine
// blocked, typically in a long poll), then runs during, stops the broker, and
// returns its log. It must run inside synctest.Test, so during can advance the
// fake clock with time.Sleep followed by synctest.Wait.
func runBroker(t *testing.T, cfg config, during func()) string {
	t.Helper()
	var logs syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- cmdBrokerd(ctx, cfg, log.New(&logs, "", 0)) }()
	synctest.Wait()
	if during != nil {
		during()
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("broker: %v", err)
	}
	return logs.String()
}

// brokerTest runs body in a synctest bubble with a fresh fake API and config.
func brokerTest(t *testing.T, body func(t *testing.T, f *fakeAPI, cfg config)) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeAPI(t)
		body(t, f, testConfig(t, f))
	})
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestBrokerRoutesRepliesAndDropsTheRest(t *testing.T) {
	brokerTest(t, func(t *testing.T, f *fakeAPI, cfg config) {
		f.queue("getUpdates", `{"ok":true,"result":[
			{"update_id":100,"callback_query":{"id":"cb1","from":{"id":42},"message":{"message_id":7},"data":"yes"}},
			{"update_id":101,"callback_query":{"id":"cb2","from":{"id":666},"message":{"message_id":8},"data":"evil"}},
			{"update_id":102,"message":{"message_id":20,"from":{"id":42},"text":"us-east","reply_to_message":{"message_id":9}}},
			{"update_id":103,"message":{"message_id":21,"from":{"id":42},"text":"hello?"}},
			{"update_id":104,"message":{"message_id":22,"from":{"id":666},"text":"x","reply_to_message":{"message_id":10}}}
		]}`)
		logs := runBroker(t, cfg, nil)

		dir := replyDir(cfg.stateDir)
		for id, want := range map[string]string{"7": "yes", "9": "us-east"} {
			got, err := os.ReadFile(filepath.Join(dir, id))
			if err != nil || string(got) != want {
				t.Errorf("reply %s = %q, %v; want %q", id, got, err, want)
			}
		}
		for _, id := range []string{"8", "10", "20", "21"} {
			if fileExists(filepath.Join(dir, id)) {
				t.Errorf("reply %s should not have been routed", id)
			}
		}
		if got, _ := os.ReadFile(filepath.Join(cfg.stateDir, "offset")); string(got) != "105" {
			t.Errorf("offset = %q, want 105 (every update acknowledged)", got)
		}
		if acks := f.callsTo("answerCallbackQuery"); len(acks) != 1 || acks[0].params.Get("callback_query_id") != "cb1" {
			t.Errorf("answerCallbackQuery calls = %v, want one for cb1", acks)
		}
		for _, want := range []string{
			"routed button tap to 7 (3 bytes)",
			"routed reply to 9 (7 bytes)",
			"drop update 101: button tap from unknown user 666",
			"drop update 103: plain message, not a reply",
			"drop update 104: message from unknown user 666",
		} {
			if !strings.Contains(logs, want) {
				t.Errorf("log missing %q; got:\n%s", want, logs)
			}
		}
		if strings.Contains(logs, "us-east") {
			t.Error("log must not contain reply text")
		}
	})
}

func TestBrokerResumesFromSavedOffset(t *testing.T) {
	brokerTest(t, func(t *testing.T, f *fakeAPI, cfg config) {
		os.MkdirAll(cfg.stateDir, 0o755)
		os.WriteFile(filepath.Join(cfg.stateDir, "offset"), []byte("991524063\n"), 0o644)
		runBroker(t, cfg, nil)
		if got := f.callsTo("getUpdates")[0].params.Get("offset"); got != "991524063" {
			t.Fatalf("first poll offset = %q, want the saved one", got)
		}
	})
}

func TestBrokerBacksOffOnPollErrors(t *testing.T) {
	brokerTest(t, func(t *testing.T, f *fakeAPI, cfg config) {
		conflict := `{"ok":false,"error_code":409,"description":"Conflict: terminated by other getUpdates request"}`
		for range 7 {
			f.queue("getUpdates", conflict)
		}
		f.queue("getUpdates", `{"ok":true,"result":[{"update_id":5,"callback_query":{"id":"c","from":{"id":42},"message":{"message_id":3},"data":"ok"}}]}`)
		f.queue("getUpdates", conflict)

		logs := runBroker(t, cfg, func() {
			time.Sleep(10 * time.Minute)
			synctest.Wait()
		})

		// Doubling from 3s, capped at 60s; a good poll is followed at once by
		// the next one, and the next failure starts again from 3s.
		want := []time.Duration{3, 6, 12, 24, 48, 60, 60, 0, 3}
		polls := f.callsTo("getUpdates")
		if len(polls) < len(want)+1 {
			t.Fatalf("only %d polls", len(polls))
		}
		for i, w := range want {
			if gap := polls[i+1].at.Sub(polls[i].at); gap != w*time.Second {
				t.Errorf("wait before poll %d = %s, want %s", i+2, gap, w*time.Second)
			}
		}
		if !fileExists(filepath.Join(replyDir(cfg.stateDir), "3")) {
			t.Error("update after the errors was not routed")
		}
		if !strings.Contains(logs, "another process is polling this bot") || !strings.Contains(logs, "retrying in 1m0s") {
			t.Errorf("409 backoff not explained in log:\n%s", logs)
		}
		if strings.Contains(logs, testToken) {
			t.Error("log leaks token")
		}
	})
}

func TestBrokerRefusesSecondInstance(t *testing.T) {
	f := newFakeAPI(t)
	cfg := testConfig(t, f)
	lock, err := acquireLock(lockPath(cfg.stateDir))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	err = cmdBrokerd(context.Background(), cfg, log.New(io.Discard, "", 0))
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("already running (pid %d)", os.Getpid())) {
		t.Fatalf("err = %v, want already running", err)
	}
}

func TestBrokerRejectsBadAllowlist(t *testing.T) {
	f := newFakeAPI(t)
	cfg := testConfig(t, f)
	cfg.chatID = ""
	if err := cmdBrokerd(context.Background(), cfg, log.New(io.Discard, "", 0)); err == nil {
		t.Fatal("empty chat id: want error")
	}
	if len(f.callsTo("getUpdates")) != 0 {
		t.Fatal("must not poll without a valid allowlist")
	}
}

func TestStatusReportsBrokerAndReplies(t *testing.T) {
	state := t.TempDir()
	os.MkdirAll(replyDir(state), 0o755)
	writeReply(replyDir(state), 1, "a")
	writeReply(replyDir(state), 2, "b")

	var out bytes.Buffer
	cmdStatus(state, &out)
	if !strings.Contains(out.String(), "broker: not running") || !strings.Contains(out.String(), "replies not yet claimed: 2") {
		t.Fatalf("status = %q", out.String())
	}

	lock, err := acquireLock(lockPath(state))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	out.Reset()
	cmdStatus(state, &out)
	if !strings.Contains(out.String(), fmt.Sprintf("broker: running (pid %d)", os.Getpid())) {
		t.Fatalf("status = %q", out.String())
	}
}

func TestNotifyMarksQuestionsPending(t *testing.T) {
	f := newFakeAPI(t)
	cfg := testConfig(t, f)
	f.queue("sendMessage", `{"ok":true,"result":{"message_id":31}}`)
	if err := cmdNotify(cfg, []string{"--force-reply", "q?"}, nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !fileExists(markerPath(replyDir(cfg.stateDir), 31, "pending")) {
		t.Fatal("question not marked pending")
	}
	f.queue("sendMessage", `{"ok":true,"result":{"message_id":32}}`)
	cmdNotify(cfg, []string{"plain"}, nil, io.Discard)
	if fileExists(markerPath(replyDir(cfg.stateDir), 32, "pending")) {
		t.Fatal("plain notify must not be marked pending")
	}
}

func TestAwaitClosesQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state := t.TempDir()
		dir := replyDir(state)
		markPending(dir, 1)
		markPending(dir, 2)
		writeReply(dir, 1, "yes")

		cmdAwait(context.Background(), state, []string{"1"}, io.Discard, io.Discard)
		cmdAwait(context.Background(), state, []string{"2", "--timeout", "1"}, io.Discard, io.Discard)

		for id, want := range map[int64]string{1: "answered", 2: "timed out"} {
			if fileExists(markerPath(dir, id, "pending")) {
				t.Errorf("%d still pending", id)
			}
			if got := closedReason(dir, id); got != want {
				t.Errorf("closedReason(%d) = %q, want %q", id, got, want)
			}
		}
	})
}

func TestSweepRemovesOnlyOldFiles(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for name, age := range map[string]time.Duration{
		"1": 25 * time.Hour, "1.pending": 25 * time.Hour, "3.closed": 31 * 24 * time.Hour, ".tmp.x": 48 * time.Hour,
		"2": time.Hour, "2.pending": time.Minute, "1.closed": 25 * time.Hour,
	} {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("x"), 0o600)
		os.Chtimes(p, now.Add(-age), now.Add(-age))
	}
	n, err := sweep(dir, replyMaxAge, now)
	if err != nil || n != 4 {
		t.Fatalf("sweep = %d, %v; want 4 removed", n, err)
	}
	// A day-old .closed marker must survive: it is what refuses a late reply.
	for _, keep := range []string{"2", "2.pending", "1.closed"} {
		if !fileExists(filepath.Join(dir, keep)) {
			t.Errorf("%s should survive", keep)
		}
	}
}

func TestBrokerSweepsOnStartAndHourly(t *testing.T) {
	brokerTest(t, func(t *testing.T, f *fakeAPI, cfg config) {
		dir := replyDir(cfg.stateDir)
		os.MkdirAll(dir, 0o755)
		writeAged := func(name string, age time.Duration) string {
			p := filepath.Join(dir, name)
			os.WriteFile(p, []byte("x"), 0o600)
			at := time.Now().Add(-age)
			os.Chtimes(p, at, at)
			return p
		}
		atStart := writeAged("14", 48*time.Hour)

		var later string
		logs := runBroker(t, cfg, func() {
			if fileExists(atStart) {
				t.Error("old reply not swept at startup")
			}
			later = writeAged("15", 25*time.Hour)
			time.Sleep(30 * time.Minute)
			synctest.Wait()
			if !fileExists(later) {
				t.Error("swept before the hourly interval")
			}
			time.Sleep(31 * time.Minute)
			synctest.Wait()
		})
		if fileExists(later) {
			t.Error("old reply not swept after an hour")
		}
		if strings.Count(logs, "swept 1 reply files") != 2 {
			t.Errorf("want two sweeps logged:\n%s", logs)
		}
	})
}

func TestBrokerConfirmsRoutedReplies(t *testing.T) {
	brokerTest(t, func(t *testing.T, f *fakeAPI, cfg config) {
		f.queue("getUpdates", `{"ok":true,"result":[
			{"update_id":1,"callback_query":{"id":"cb","from":{"id":42},"data":"yes",
				"message":{"message_id":7,"chat":{"id":42},"reply_markup":{"inline_keyboard":[[{"text":"Yes","callback_data":"yes"},{"text":"No","callback_data":"no"}]]}}}},
			{"update_id":2,"message":{"message_id":20,"chat":{"id":42},"from":{"id":42},"text":"ok","reply_to_message":{"message_id":9}}},
			{"update_id":3,"callback_query":{"id":"cb2","from":{"id":42},"data":"tg:noop","message":{"message_id":7,"chat":{"id":42}}}}
		]}`)
		runBroker(t, cfg, nil)

		acks := f.callsTo("answerCallbackQuery")
		if len(acks) != 2 || acks[0].params.Get("text") != "Received: Yes" || acks[1].params.Get("text") != "Already received" {
			t.Errorf("toasts = %v", acks)
		}
		edits := f.callsTo("editMessageReplyMarkup")
		if len(edits) != 1 || edits[0].params.Get("message_id") != "7" ||
			edits[0].params.Get("reply_markup") != `{"inline_keyboard":[[{"text":"✓ Yes","callback_data":"tg:noop"}]]}` {
			t.Errorf("editMessageReplyMarkup calls = %v", edits)
		}
		reactions := f.callsTo("setMessageReaction")
		if len(reactions) != 1 || reactions[0].params.Get("message_id") != "20" || !strings.Contains(reactions[0].params.Get("reaction"), ackReaction) {
			t.Errorf("reactions = %v", reactions)
		}
		if got, _ := os.ReadFile(filepath.Join(replyDir(cfg.stateDir), "7")); string(got) != "yes" {
			t.Errorf("noop tap must not overwrite the routed reply, got %q", got)
		}
	})
}

func TestBrokerRefusesClosedQuestionsWithHint(t *testing.T) {
	brokerTest(t, func(t *testing.T, f *fakeAPI, cfg config) {
		dir := replyDir(cfg.stateDir)
		os.MkdirAll(dir, 0o755)
		closeQuestion(dir, 9, "timed out")
		closeQuestion(dir, 7, "answered")
		f.queue("getUpdates", `{"ok":true,"result":[
			{"update_id":1,"message":{"message_id":20,"chat":{"id":42},"from":{"id":42},"text":"late","reply_to_message":{"message_id":9}}},
			{"update_id":2,"callback_query":{"id":"cb","from":{"id":42},"data":"yes","message":{"message_id":7,"chat":{"id":42}}}},
			{"update_id":3,"message":{"message_id":21,"chat":{"id":42},"from":{"id":42},"text":"hello?"}}
		]}`)
		logs := runBroker(t, cfg, nil)

		for _, id := range []string{"7", "9"} {
			if fileExists(filepath.Join(dir, id)) {
				t.Errorf("reply to closed question %s was routed", id)
			}
		}
		hints := f.callsTo("sendMessage")
		if len(hints) != 2 {
			t.Fatalf("hints = %v, want 2", hints)
		}
		if h := hints[0].params; h.Get("reply_to_message_id") != "20" || h.Get("text") != "Not routed: that question already timed out." {
			t.Errorf("late-reply hint = %v", h)
		}
		if h := hints[1].params; h.Get("reply_to_message_id") != "21" || !strings.Contains(h.Get("text"), "swipe-reply") {
			t.Errorf("plain-message hint = %v", h)
		}
		if a := f.callsTo("answerCallbackQuery"); len(a) != 1 || a[0].params.Get("text") != "Not routed: that question was already answered" {
			t.Errorf("closed tap toast = %v", a)
		}
		if e := f.callsTo("editMessageReplyMarkup"); len(e) != 1 || e[0].params.Get("reply_markup") != `{"inline_keyboard":[]}` {
			t.Errorf("closed question's buttons not removed: %v", e)
		}
		if len(f.callsTo("setMessageReaction")) != 0 {
			t.Error("refused replies must not get a 👍")
		}
		if !strings.Contains(logs, "drop update 1: reply to 9, which already timed out") {
			t.Errorf("log missing drop reason:\n%s", logs)
		}
	})
}

func TestBrokerHandlesIncompleteUpdates(t *testing.T) {
	brokerTest(t, func(t *testing.T, f *fakeAPI, cfg config) {
		f.queue("getUpdates", `{"ok":true,"result":[
			{"update_id":1,"message":{"message_id":20,"chat":{"id":42},"from":{"id":42},"reply_to_message":{"message_id":9}}},
			{"update_id":2,"callback_query":{"id":"cb","from":{"id":42},"data":"yes"}},
			{"update_id":3,"message":{"message_id":21,"chat":{"id":42},"text":"no sender","reply_to_message":{"message_id":10}}}
		]}`)
		logs := runBroker(t, cfg, nil)

		if h := f.callsTo("sendMessage"); len(h) != 1 || h[0].params.Get("text") != "Not routed: only text replies are supported." {
			t.Errorf("text-less reply hint = %v", h)
		}
		if a := f.callsTo("answerCallbackQuery"); len(a) != 1 || a[0].params.Get("text") != "Not routed: the question is too old" {
			t.Errorf("tap without message toast = %v", a)
		}
		for _, id := range []string{"9", "10"} {
			if fileExists(filepath.Join(replyDir(cfg.stateDir), id)) {
				t.Errorf("reply %s should not have been routed", id)
			}
		}
		if !strings.Contains(logs, "drop update 3: message from unknown user 0") {
			t.Errorf("message without sender not dropped:\n%s", logs)
		}
	})
}
