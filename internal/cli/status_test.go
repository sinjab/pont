package cli

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/sinjab/pont/internal/whatsapp"
)

const statusBroadcastJID = "status@broadcast"

// findCmd resolves a command by its path from the root. It names no new
// package symbol, so this file compiles — and fails by assertion — before
// the status commands exist.
func findCmd(cmd *cobra.Command, path ...string) *cobra.Command {
	for _, name := range path {
		var next *cobra.Command
		for _, sub := range cmd.Commands() {
			if sub.Name() == name {
				next = sub
				break
			}
		}
		if next == nil {
			return nil
		}
		cmd = next
	}
	return cmd
}

// runStatusCommand runs the real command/receipt path with all state under a
// temp dir (runReceiptCommand), after resetting the status commands' flag
// globals — cobra binds them once at init, so in-process runs otherwise leak
// the previous invocation's flags.
func runStatusCommand(t *testing.T, args ...string) (string, error) {
	t.Helper()
	statusFile, statusCaption, statusBackground = "", "", ""
	return runReceiptCommand(t, args...)
}

// fakeStatusSender records what the status commands hand to the client —
// the messageSender fake's status counterpart.
type fakeStatusSender struct {
	result *whatsapp.SendMessageResult
	err    error

	called string
	// SendStatusText arguments
	text                     string
	textArgb, backgroundArgb *uint32
	// SendStatusMedia arguments
	path, caption string
}

func (f *fakeStatusSender) SendStatusText(text string, textArgb, backgroundArgb *uint32) (*whatsapp.SendMessageResult, error) {
	f.called = "text"
	f.text, f.textArgb, f.backgroundArgb = text, textArgb, backgroundArgb
	return f.result, f.err
}

func (f *fakeStatusSender) SendStatusMedia(path, caption string) (*whatsapp.SendMessageResult, error) {
	f.called = "media"
	f.path, f.caption = path, caption
	return f.result, f.err
}

func stubStatusSender(t *testing.T, fake *fakeStatusSender) {
	t.Helper()
	old := withStatusSender
	t.Cleanup(func() { withStatusSender = old })
	withStatusSender = func(fn func(statusSender) error) error { return fn(fake) }
}

// forbidStatusConnection fails the test if a command reaches the connection
// layer: usage errors must be rejected before any connection is attempted.
func forbidStatusConnection(t *testing.T) {
	t.Helper()
	old := withStatusSender
	t.Cleanup(func() { withStatusSender = old })
	withStatusSender = func(func(statusSender) error) error {
		t.Fatal("must not connect")
		return nil
	}
}

func u32(v uint32) *uint32 { return &v }

func sameU32(a, b *uint32) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// TestStatusCommandRegistration: `pont status` is a top-level group listing
// `post` and `text`, and it does not collide with the pre-existing
// `pont auth status` (connection status).
func TestStatusCommandRegistration(t *testing.T) {
	if findCmd(rootCmd, "status") == nil {
		t.Error("`pont status` command group is not registered")
	}
	if findCmd(rootCmd, "status", "post") == nil {
		t.Error("`pont status post` is not registered")
	}
	if findCmd(rootCmd, "status", "text") == nil {
		t.Error("`pont status text` is not registered")
	}
	if auth := findCmd(rootCmd, "auth", "status"); auth == nil || auth.Short != "Show connection status and database stats" {
		t.Error("`pont auth status` must keep its connection-status meaning")
	}

	out, err := runStatusCommand(t, "status", "--help")
	if err != nil {
		t.Fatalf("pont status --help: %v", err)
	}
	for _, name := range []string{"post", "text"} {
		if !strings.Contains(out, "  "+name+" ") {
			t.Errorf("pont status --help does not list %q:\n%s", name, out)
		}
	}
}

// TestStatusUsageErrors: malformed status invocations are usage errors
// (exit 2) that print no receipt and never reach a connection — the `send`
// contract.
func TestStatusUsageErrors(t *testing.T) {
	forbidStatusConnection(t)
	for _, tc := range []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"post without file or text", []string{"status", "post"}, "--file"},
		{"post with only a caption", []string{"status", "post", "--caption", "hi"}, "--file"},
		{"post with a non-media file", []string{"status", "post", "--file", "notes.pdf"}, "image"},
		{"post with an audio file", []string{"status", "post", "--file", "voice.ogg"}, "image"},
		{"post with file and positional text", []string{"status", "post", "--file", "photo.jpg", "hello"}, "--caption"},
		{"text without text", []string{"status", "text"}, "text"},
		{"text with blank text", []string{"status", "text", "   "}, "text"},
		{"text with unknown colour name", []string{"status", "text", "hi", "--background", "nope"}, "background"},
		{"text with malformed hex", []string{"status", "text", "hi", "--background", "#12"}, "background"},
		{"text with non-hex digits", []string{"status", "text", "hi", "--background", "#1faa5g"}, "background"},
		{"post with unknown flag", []string{"status", "post", "--file", "a.jpg", "--unknown"}, "unknown flag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runStatusCommand(t, tc.args...)
			if got := ExitCode(err); got != 2 {
				t.Errorf("exit = %d, want 2 (error: %v)", got, err)
			}
			if out != "" {
				t.Errorf("usage error printed a receipt: %q", out)
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want it to mention %q", err, tc.wantErr)
			}
		})
	}
}

// TestStatusTextPassesTextAndColours: `status text` hands the client the
// joined text plus the resolved colours — no background for a plain status;
// an opaque ARGB background (#RRGGBB or a CSS colour-keyword name) paired
// with a black/white text colour chosen for contrast.
func TestStatusTextPassesTextAndColours(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		args                     []string
		text                     string
		textArgb, backgroundArgb *uint32
	}{
		{"plain", []string{"status", "text", "Hello"}, "Hello", nil, nil},
		{"multiword", []string{"status", "text", "good", "morning"}, "good morning", nil, nil},
		{"hex", []string{"status", "text", "Hello", "--background", "#1faa59"}, "Hello", u32(0xff000000), u32(0xff1faa59)},
		{"bare hex", []string{"status", "text", "Hello", "--background", "1FAA59"}, "Hello", u32(0xff000000), u32(0xff1faa59)},
		{"dark name", []string{"status", "text", "Hello", "--background", "black"}, "Hello", u32(0xffffffff), u32(0xff000000)},
		{"light name", []string{"status", "text", "Hello", "--background", "yellow"}, "Hello", u32(0xff000000), u32(0xffffff00)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeStatusSender{result: statusReceipt()}
			stubStatusSender(t, fake)
			if _, err := runStatusCommand(t, tc.args...); err != nil {
				t.Fatalf("status text: %v", err)
			}
			if fake.called != "text" || fake.text != tc.text {
				t.Errorf("client got %s(%q), want text(%q)", fake.called, fake.text, tc.text)
			}
			if !sameU32(fake.textArgb, tc.textArgb) || !sameU32(fake.backgroundArgb, tc.backgroundArgb) {
				t.Errorf("colours: text=%v background=%v, want text=%v background=%v",
					derefU32(fake.textArgb), derefU32(fake.backgroundArgb), derefU32(tc.textArgb), derefU32(tc.backgroundArgb))
			}
		})
	}
}

func derefU32(p *uint32) any {
	if p == nil {
		return nil
	}
	return *p
}

// TestStatusPostPassesFileAndCaption: `status post` hands the client the
// file path and caption untouched, and positional text becomes a plain text
// status.
func TestStatusPostPassesFileAndCaption(t *testing.T) {
	for _, tc := range []struct {
		name, called, path, caption, text string
		args                              []string
	}{
		{"image with caption", "media", "photo.jpg", "Check this out", "", []string{"status", "post", "--file", "photo.jpg", "--caption", "Check this out"}},
		{"video without caption", "media", "clip.mp4", "", "", []string{"status", "post", "--file", "clip.mp4"}},
		{"uppercase extension", "media", "SUMMER.JPG", "", "", []string{"status", "post", "--file", "SUMMER.JPG"}},
		{"mov video", "media", "holiday.mov", "trip", "", []string{"status", "post", "--file", "holiday.mov", "--caption", "trip"}},
		{"text via post", "text", "", "", "Hello from the terminal", []string{"status", "post", "Hello", "from", "the", "terminal"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeStatusSender{result: statusReceipt()}
			stubStatusSender(t, fake)
			if _, err := runStatusCommand(t, tc.args...); err != nil {
				t.Fatalf("status post: %v", err)
			}
			if fake.called != tc.called || fake.path != tc.path || fake.caption != tc.caption || fake.text != tc.text {
				t.Errorf("client got %s(path=%q caption=%q text=%q), want %s(path=%q caption=%q text=%q)",
					fake.called, fake.path, fake.caption, fake.text, tc.called, tc.path, tc.caption, tc.text)
			}
			if tc.called == "text" && (fake.textArgb != nil || fake.backgroundArgb != nil) {
				t.Errorf("plain text via post must carry no colours")
			}
		})
	}
}

func statusReceipt() *whatsapp.SendMessageResult {
	return &whatsapp.SendMessageResult{Success: true, MessageID: "STATUS1", ChatJID: statusBroadcastJID, Timestamp: "2026-12-11T09:30:00Z"}
}

// TestStatusReceiptShape: a posted status prints one receipt in the send
// result shape — message_id, chat_jid "status@broadcast", timestamp — and
// nothing else.
func TestStatusReceiptShape(t *testing.T) {
	commands := []struct {
		name string
		args []string
	}{
		{"text", []string{"status", "text", "Hello"}},
		{"post", []string{"status", "post", "--file", "photo.jpg", "--caption", "Check this out"}},
	}
	for _, command := range commands {
		for _, format := range []string{"json", "jsonl", "human"} {
			t.Run(command.name+"/"+format, func(t *testing.T) {
				fake := &fakeStatusSender{result: statusReceipt()}
				stubStatusSender(t, fake)
				out, err := runStatusCommand(t, append([]string{"--format", format}, command.args...)...)
				if err != nil {
					t.Fatalf("status: %v", err)
				}
				if format == "human" {
					if !strings.Contains(out, "STATUS1") || strings.HasPrefix(strings.TrimSpace(out), "{") {
						t.Errorf("human receipt: %q", out)
					}
					return
				}
				var receipt map[string]any
				if err := json.Unmarshal([]byte(out), &receipt); err != nil {
					t.Fatalf("receipt is not one JSON object: %q (%v)", out, err)
				}
				if len(receipt) != 3 || receipt["message_id"] != "STATUS1" ||
					receipt["chat_jid"] != statusBroadcastJID || receipt["timestamp"] != "2026-12-11T09:30:00Z" {
					t.Errorf("unexpected receipt: %s", out)
				}
			})
		}
	}
}

// TestStatusFailureExitStatus: a nil error alone proves nothing (the
// messageSender contract) — every non-success outcome exits 1 with no
// receipt on stdout, for both status commands.
func TestStatusFailureExitStatus(t *testing.T) {
	cause := errors.New("websocket disconnected before message send returned response")
	results := []struct {
		name   string
		result *whatsapp.SendMessageResult
		err    error
	}{
		{"client error", nil, cause},
		{"error with receipt", statusReceipt(), cause},
		{"nil receipt", nil, nil},
		{"failed result", &whatsapp.SendMessageResult{Message: "not connected"}, nil},
		{"failed result with id", &whatsapp.SendMessageResult{MessageID: "STATUS1"}, nil},
		{"missing id", &whatsapp.SendMessageResult{Success: true}, nil},
		{"blank id", &whatsapp.SendMessageResult{Success: true, MessageID: " \t"}, nil},
	}
	commands := []struct {
		name string
		args []string
	}{
		{"text", []string{"status", "text", "Hello"}},
		{"post", []string{"status", "post", "--file", "photo.jpg"}},
	}
	for _, command := range commands {
		for _, result := range results {
			t.Run(command.name+"/"+result.name, func(t *testing.T) {
				stubStatusSender(t, &fakeStatusSender{result: result.result, err: result.err})
				out, err := runStatusCommand(t, command.args...)
				if got := ExitCode(err); got != 1 {
					t.Errorf("exit = %d, want 1 (error: %v)", got, err)
				}
				if out != "" {
					t.Errorf("failure printed a receipt: %q", out)
				}
				if result.err != nil && !errors.Is(err, result.err) {
					t.Errorf("underlying error lost: %v", err)
				}
			})
		}
	}
}

func TestStatusConnectionFailure(t *testing.T) {
	cause := errors.New("connection aborted")
	old := withStatusSender
	t.Cleanup(func() { withStatusSender = old })
	withStatusSender = func(func(statusSender) error) error { return cause }
	for _, args := range [][]string{
		{"status", "text", "Hello"},
		{"status", "post", "--file", "photo.jpg"},
	} {
		out, err := runStatusCommand(t, args...)
		if ExitCode(err) != 1 || !errors.Is(err, cause) || out != "" {
			t.Errorf("%v: stdout=%q error=%v exit=%d", args, out, err, ExitCode(err))
		}
	}
}

// TestStatusValidatedCommandsReachTheConnection runs the REAL wiring against
// an empty temp data dir (never the live store): a well-formed status gets
// past argument validation and stops only at the missing session — proving
// the command is wired to WithConnection like the other send commands.
func TestStatusValidatedCommandsReachTheConnection(t *testing.T) {
	for _, args := range [][]string{
		{"status", "text", "Hello"},
		{"status", "text", "Hello", "--background", "blue"},
		{"status", "post", "Hello"},
		{"status", "post", "--file", "photo.jpg", "--caption", "Check this out"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			out, err := runStatusCommand(t, args...)
			if ExitCode(err) != 1 || err == nil || !strings.Contains(err.Error(), "not authenticated") {
				t.Errorf("stdout=%q error=%v exit=%d, want the unauthenticated exit 1", out, err, ExitCode(err))
			}
			if out != "" {
				t.Errorf("unauthenticated run printed a receipt: %q", out)
			}
		})
	}
}

// TestStatusBackgroundParsing covers the --background resolver on its own:
// empty, CSS colour-keyword names, hex with/without "#", and the rejections.
func TestStatusBackgroundParsing(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want *uint32
	}{
		{"", nil},
		{"black", u32(0xff000000)},
		{"BLUE", u32(0xff0000ff)},
		{" gray ", u32(0xff808080)},
		{"#1faa59", u32(0xff1faa59)},
		{"1FAA59", u32(0xff1faa59)},
		{" #FFFFFF", u32(0xffffffff)},
	} {
		got, err := parseStatusBackground(tc.in)
		if err != nil || !sameU32(got, tc.want) {
			t.Errorf("parseStatusBackground(%q) = %v, %v; want %v", tc.in, derefU32(got), err, derefU32(tc.want))
		}
	}
	for _, in := range []string{"nope", "#12", "#12345", "#1234567", "#gggggg", "#1faa5g", "0x1faa59", "ffffff white"} {
		got, err := parseStatusBackground(in)
		if err == nil || got != nil {
			t.Errorf("parseStatusBackground(%q) = %v, %v; want a usage error", in, derefU32(got), err)
			continue
		}
		if !strings.Contains(err.Error(), "background "+strconv.Quote(in)) {
			t.Errorf("error must name the rejected value: %v", err)
		}
	}
	// The rejection doubles as help: it lists the accepted names.
	if _, err := parseStatusBackground("nope"); !strings.Contains(err.Error(), "blue") || !strings.Contains(err.Error(), "#RRGGBB") {
		t.Errorf("error must list the accepted names and the hex form: %v", err)
	}
}

// TestStatusTextColourContrast: the text colour paired with a background is
// black or white, whichever contrasts more.
func TestStatusTextColourContrast(t *testing.T) {
	for bg, want := range map[uint32]uint32{
		0xff000000: 0xffffffff, // black background → white text
		0xff1faa59: 0xff000000, // WhatsApp-green-ish mid tone → black text
		0xffffffff: 0xff000000, // white background → black text
		0xffffff00: 0xff000000, // yellow → black text
		0xff0000ff: 0xffffffff, // blue → white text
	} {
		if got := statusTextColour(bg); got != want {
			t.Errorf("statusTextColour(%#08x) = %#08x, want %#08x", bg, got, want)
		}
	}
}
