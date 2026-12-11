package whatsapp

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// Status posts through their REAL call site, network stubbed: the send seam
// records (jid, message) and the upload seam records (bytes, media type), the
// ForwardMessage precedent in persist_own_send_test.go. No session, socket
// or live store is involved.

type statusUploadRecord struct {
	data      []byte
	mediaType whatsmeow.MediaType
}

var statusUploadKey = []byte("0123456789abcdef0123456789abcdef")

func newStatusTestClient(t *testing.T, sendErr error) (*Client, *[]sentRecord, *[]statusUploadRecord) {
	t.Helper()
	c, _ := newPersistTestClient(t)
	sent := &[]sentRecord{}
	uploads := &[]statusUploadRecord{}
	c.isConnectedFn = func() bool { return true }
	c.sendMessage = func(_ context.Context, jid types.JID, m *waE2E.Message) (whatsmeow.SendResponse, error) {
		if sendErr != nil {
			return whatsmeow.SendResponse{}, sendErr
		}
		*sent = append(*sent, sentRecord{jid: jid, msg: m})
		return whatsmeow.SendResponse{ID: "status-out-1", Timestamp: time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)}, nil
	}
	oldUpload := uploadStatusMedia
	uploadStatusMedia = func(_ *Client, _ context.Context, data []byte, mediaType whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
		*uploads = append(*uploads, statusUploadRecord{data: data, mediaType: mediaType})
		return whatsmeow.UploadResponse{
			URL:           "https://mmg.example/status",
			DirectPath:    "/mmg/status",
			MediaKey:      statusUploadKey,
			FileEncSHA256: []byte("enc-sha"),
			FileSHA256:    []byte("plain-sha"),
			FileLength:    uint64(len(data)),
		}, nil
	}
	t.Cleanup(func() { uploadStatusMedia = oldUpload })
	return c, sent, uploads
}

func writeStatusMedia(t *testing.T, name string, size int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, bytes.Repeat([]byte{0x5a}, size), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func ownStatusRows(t *testing.T, c *Client) int {
	t.Helper()
	var n int
	if err := c.Store.Messages.QueryRow(`SELECT COUNT(*) FROM messages WHERE is_from_me = 1`).Scan(&n); err != nil {
		t.Fatalf("count own rows: %v", err)
	}
	return n
}

// TestStatusSendTargetsStatusBroadcast: every variant goes out as exactly
// one message addressed to types.StatusBroadcastJID, and the receipt names
// that chat.
func TestStatusSendTargetsStatusBroadcast(t *testing.T) {
	c, sent, _ := newStatusTestClient(t, nil)

	textRes, err := c.SendStatusText("Hello", nil, nil)
	if err != nil {
		t.Fatalf("text status: %v", err)
	}
	imageRes, err := c.SendStatusMedia(writeStatusMedia(t, "photo.jpg", 64), "cap")
	if err != nil {
		t.Fatalf("image status: %v", err)
	}
	videoRes, err := c.SendStatusMedia(writeStatusMedia(t, "clip.mp4", 48), "")
	if err != nil {
		t.Fatalf("video status: %v", err)
	}

	if len(*sent) != 3 {
		t.Fatalf("3 status posts must make 3 sends, got %d", len(*sent))
	}
	for i, rec := range *sent {
		if rec.jid != types.StatusBroadcastJID || rec.jid.String() != "status@broadcast" {
			t.Errorf("send %d addressed to %s, want %s (status@broadcast)", i, rec.jid, types.StatusBroadcastJID)
		}
	}
	for i, res := range []*SendMessageResult{textRes, imageRes, videoRes} {
		if !res.Success || res.MessageID != "status-out-1" || res.ChatJID != "status@broadcast" || res.Timestamp != "2026-12-11T09:30:00Z" {
			t.Errorf("receipt %d = %+v", i, res)
		}
	}
}

// TestStatusTextMessageConstruction: a text status is an ExtendedTextMessage
// carrying the text — bare for a plain status, with the caller's ARGB
// colours passed through untouched for a styled one. No other payload.
func TestStatusTextMessageConstruction(t *testing.T) {
	c, sent, uploads := newStatusTestClient(t, nil)

	if _, err := c.SendStatusText("Salam, how are you?", nil, nil); err != nil {
		t.Fatalf("plain text status: %v", err)
	}
	if _, err := c.SendStatusText("Coloured", u32(0xff000000), u32(0xff1faa59)); err != nil {
		t.Fatalf("styled text status: %v", err)
	}
	if len(*sent) != 2 {
		t.Fatalf("2 text statuses must make 2 sends, got %d", len(*sent))
	}
	if len(*uploads) != 0 {
		t.Fatalf("a text status must upload nothing, got %d uploads", len(*uploads))
	}

	plain := (*sent)[0].msg
	et := plain.GetExtendedTextMessage()
	if et == nil || plain.Conversation != nil || plain.ImageMessage != nil || plain.VideoMessage != nil {
		t.Fatalf("plain text status must be an ExtendedTextMessage and nothing else: %s", plain.String())
	}
	if et.GetText() != "Salam, how are you?" {
		t.Errorf("text = %q", et.GetText())
	}
	if et.TextArgb != nil || et.BackgroundArgb != nil {
		t.Errorf("a plain status must carry no colours: text=%v background=%v", et.TextArgb, et.BackgroundArgb)
	}

	styled := (*sent)[1].msg.GetExtendedTextMessage()
	if styled.GetText() != "Coloured" {
		t.Errorf("styled text = %q", styled.GetText())
	}
	if styled.TextArgb == nil || *styled.TextArgb != 0xff000000 {
		t.Errorf("textArgb = %v, want 0xff000000", styled.TextArgb)
	}
	if styled.BackgroundArgb == nil || *styled.BackgroundArgb != 0xff1faa59 {
		t.Errorf("backgroundArgb = %v, want 0xff1faa59", styled.BackgroundArgb)
	}
}

// TestStatusMediaMessageConstruction: an image/video status uploads the
// file's bytes under the matching media key (the `send --file` upload lane)
// and carries the upload handle plus the caption — the same fields SendMedia
// sets.
func TestStatusMediaMessageConstruction(t *testing.T) {
	c, sent, uploads := newStatusTestClient(t, nil)

	if _, err := c.SendStatusMedia(writeStatusMedia(t, "photo.jpg", 64), "a caption"); err != nil {
		t.Fatalf("image status: %v", err)
	}
	if _, err := c.SendStatusMedia(writeStatusMedia(t, "clip.mp4", 48), "clip!"); err != nil {
		t.Fatalf("video status: %v", err)
	}
	if _, err := c.SendStatusMedia(writeStatusMedia(t, "shot.png", 16), ""); err != nil {
		t.Fatalf("caption-less image status: %v", err)
	}
	if len(*sent) != 3 || len(*uploads) != 3 {
		t.Fatalf("3 media statuses must make 3 uploads + 3 sends, got %d uploads / %d sends", len(*uploads), len(*sent))
	}
	for i, want := range []struct {
		mediaType whatsmeow.MediaType
		size      int
	}{{whatsmeow.MediaImage, 64}, {whatsmeow.MediaVideo, 48}, {whatsmeow.MediaImage, 16}} {
		if got := (*uploads)[i]; got.mediaType != want.mediaType || !bytes.Equal(got.data, bytes.Repeat([]byte{0x5a}, want.size)) {
			t.Errorf("upload %d = (%q, %d bytes), want the file's %d bytes under %q", i, got.mediaType, len(got.data), want.size, want.mediaType)
		}
	}

	image := (*sent)[0].msg
	img := image.GetImageMessage()
	if img == nil || image.VideoMessage != nil || image.GetExtendedTextMessage() != nil {
		t.Fatalf("photo.jpg must build an ImageMessage and nothing else: %s", image.String())
	}
	if img.GetCaption() != "a caption" || img.GetMimetype() != "image/jpeg" {
		t.Errorf("caption = %q mimetype = %q", img.GetCaption(), img.GetMimetype())
	}

	video := (*sent)[1].msg
	vid := video.GetVideoMessage()
	if vid == nil || video.ImageMessage != nil {
		t.Fatalf("clip.mp4 must build a VideoMessage and nothing else: %s", video.String())
	}
	if vid.GetCaption() != "clip!" || vid.GetMimetype() != "video/mp4" {
		t.Errorf("caption = %q mimetype = %q", vid.GetCaption(), vid.GetMimetype())
	}

	if img.GetURL() != "https://mmg.example/status" || img.GetDirectPath() != "/mmg/status" {
		t.Errorf("handle: url = %q direct_path = %q", img.GetURL(), img.GetDirectPath())
	}
	if !bytes.Equal(img.GetMediaKey(), statusUploadKey) || !bytes.Equal(img.GetFileEncSHA256(), []byte("enc-sha")) || !bytes.Equal(img.GetFileSHA256(), []byte("plain-sha")) {
		t.Errorf("media key / hashes not copied from the upload handle")
	}
	if img.GetFileLength() != 64 {
		t.Errorf("file_length = %d, want 64", img.GetFileLength())
	}
	if vid.GetURL() != "https://mmg.example/status" || vid.GetDirectPath() != "/mmg/status" || !bytes.Equal(vid.GetMediaKey(), statusUploadKey) || vid.GetFileLength() != 48 {
		t.Errorf("video handle: %+v", vid)
	}

	if captionless := (*sent)[2].msg.GetImageMessage(); captionless == nil || captionless.GetCaption() != "" || captionless.GetFileLength() != 16 {
		t.Errorf("caption-less image: %+v", captionless)
	}
}

// TestStatusMediaRefusalsSendNothing: a status carries image or video only —
// anything else is refused before a byte is uploaded.
func TestStatusMediaRefusalsSendNothing(t *testing.T) {
	c, sent, uploads := newStatusTestClient(t, nil)
	for _, name := range []string{"notes.pdf", "voice.ogg", "archive.xyz", "noextension"} {
		res, err := c.SendStatusMedia(writeStatusMedia(t, name, 8), "")
		if err == nil || res.Success {
			t.Errorf("%s: a status must refuse this file", name)
		}
	}
	if len(*uploads) != 0 || len(*sent) != 0 {
		t.Fatalf("refusals must upload and send nothing: %d uploads, %d sends", len(*uploads), len(*sent))
	}
	if n := ownStatusRows(t, c); n != 0 {
		t.Fatalf("refusals must persist nothing, got %d own rows", n)
	}
}

func TestStatusMediaMissingFileSendsNothing(t *testing.T) {
	c, sent, uploads := newStatusTestClient(t, nil)
	res, err := c.SendStatusMedia(filepath.Join(t.TempDir(), "missing.jpg"), "")
	if err == nil || res.Success {
		t.Fatalf("a missing file must surface an error")
	}
	if len(*uploads) != 0 || len(*sent) != 0 {
		t.Fatalf("a missing file must upload and send nothing: %d uploads, %d sends", len(*uploads), len(*sent))
	}
}

func TestStatusUploadFailureSendsNothing(t *testing.T) {
	c, sent, _ := newStatusTestClient(t, nil)
	cause := errors.New("media server 500")
	uploadStatusMedia = func(*Client, context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
		return whatsmeow.UploadResponse{}, cause
	}
	res, err := c.SendStatusMedia(writeStatusMedia(t, "photo.jpg", 8), "")
	if !errors.Is(err, cause) || res.Success {
		t.Fatalf("upload failure must surface: res=%+v err=%v", res, err)
	}
	if len(*sent) != 0 || ownStatusRows(t, c) != 0 {
		t.Fatalf("a failed upload must send and persist nothing: %d sends", len(*sent))
	}
}

func TestStatusSendFailurePersistsNothing(t *testing.T) {
	c, _, _ := newStatusTestClient(t, errors.New("boom"))
	if _, err := c.SendStatusText("Hello", nil, nil); err == nil {
		t.Fatal("text send failure must surface")
	}
	if _, err := c.SendStatusMedia(writeStatusMedia(t, "photo.jpg", 8), ""); err == nil {
		t.Fatal("media send failure must surface")
	}
	if n := ownStatusRows(t, c); n != 0 {
		t.Fatalf("failed sends must persist no success row, got %d", n)
	}
}

func TestStatusRequiresConnection(t *testing.T) {
	c, sent, uploads := newStatusTestClient(t, nil)
	c.isConnectedFn = func() bool { return false }
	textRes, _ := c.SendStatusText("Hello", nil, nil)
	mediaRes, _ := c.SendStatusMedia(writeStatusMedia(t, "photo.jpg", 8), "")
	for _, res := range []*SendMessageResult{textRes, mediaRes} {
		if res == nil || res.Success || res.Message != "not connected" {
			t.Errorf("offline status = %+v, want the not-connected refusal", res)
		}
	}
	if len(*sent) != 0 || len(*uploads) != 0 {
		t.Fatalf("offline status must upload and send nothing")
	}
}

func TestStatusEmptyTextRefused(t *testing.T) {
	c, sent, _ := newStatusTestClient(t, nil)
	for _, text := range []string{"", "   ", "\n\t"} {
		res, err := c.SendStatusText(text, nil, nil)
		if err == nil || res.Success {
			t.Errorf("blank status text %q must be refused", text)
		}
	}
	if len(*sent) != 0 {
		t.Fatalf("blank status text must send nothing, got %d sends", len(*sent))
	}
}

// TestStatusOwnSendPersisted: like every other send lane, a posted status
// exists in the store afterwards, under the status broadcast chat.
func TestStatusOwnSendPersisted(t *testing.T) {
	c, _, _ := newStatusTestClient(t, nil)
	if _, err := c.SendStatusText("Salam", nil, nil); err != nil {
		t.Fatal(err)
	}
	var content string
	var fromMe bool
	err := c.Store.Messages.QueryRow(`SELECT content, is_from_me FROM messages WHERE id = 'status-out-1' AND chat_jid = 'status@broadcast'`).
		Scan(&content, &fromMe)
	if err != nil {
		t.Fatalf("text status row must exist under status@broadcast: %v", err)
	}
	if content != "Salam" || !fromMe {
		t.Errorf("row: content=%q is_from_me=%v", content, fromMe)
	}
}

// TestStatusMediaOwnRowCarriesFullReference: the own row keeps the caption
// as content (store invariant) and the full media reference — without key,
// hashes, direct path and length a row is neither downloadable nor
// re-forwardable.
func TestStatusMediaOwnRowCarriesFullReference(t *testing.T) {
	c, _, _ := newStatusTestClient(t, nil)
	if _, err := c.SendStatusMedia(writeStatusMedia(t, "photo.jpg", 64), "a caption"); err != nil {
		t.Fatal(err)
	}
	var content, mediaType, url, filename, directPath string
	var keyLen int
	var fileLength int64
	err := c.Store.Messages.QueryRow(`SELECT COALESCE(content,''), COALESCE(media_type,''), COALESCE(url,''), COALESCE(filename,''),
		COALESCE(direct_path,''), length(media_key), COALESCE(file_length,0)
		FROM messages WHERE id = 'status-out-1' AND chat_jid = 'status@broadcast'`).
		Scan(&content, &mediaType, &url, &filename, &directPath, &keyLen, &fileLength)
	if err != nil {
		t.Fatalf("image status row must exist under status@broadcast: %v", err)
	}
	if content != "a caption" || mediaType != "image" || url != "https://mmg.example/status" ||
		filename != "photo.jpg" || directPath != "/mmg/status" || keyLen != len(statusUploadKey) || fileLength != 64 {
		t.Errorf("row: content=%q media_type=%q url=%q filename=%q direct_path=%q keyLen=%d fileLength=%d",
			content, mediaType, url, filename, directPath, keyLen, fileLength)
	}
}

// TestStatusMediaKind: the status lane accepts what `send --file`'s
// classifier calls an image or a video, and nothing else.
func TestStatusMediaKind(t *testing.T) {
	for path, want := range map[string]string{
		"a.jpg": "image", "a.JPEG": "image", "a.jpeg": "image", "a.png": "image", "a.gif": "image", "a.webp": "image",
		"a.mp4": "video", "a.MP4": "video", "a.mov": "video", "a.avi": "video",
		"a.ogg": "", "a.pdf": "", "a.txt": "", "a.mp3": "", "noextension": "",
	} {
		if got := StatusMediaKind(path); got != want {
			t.Errorf("StatusMediaKind(%q) = %q, want %q", path, got, want)
		}
	}
}

func u32(v uint32) *uint32 { return &v }
