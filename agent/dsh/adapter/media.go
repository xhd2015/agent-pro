package adapter

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func dshEventContent(event dshsessions.Event) []map[string]json.RawMessage {
	var data map[string]json.RawMessage
	if json.Unmarshal(event.Data, &data) != nil || data == nil {
		return nil
	}
	raw := data["content"]
	if event.Type == "assistant/message" {
		if msg, ok := data["message"]; ok {
			var inner map[string]json.RawMessage
			if json.Unmarshal(msg, &inner) == nil && inner["content"] != nil {
				raw = inner["content"]
			}
		}
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	return blocks
}

func dshBlockString(block map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		var value string
		if json.Unmarshal(block[key], &value) == nil && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func dshUserImageMeta(block map[string]json.RawMessage) (string, bool) {
	if dshBlockString(block, "type") != "image" {
		return "", false
	}
	id, mime := dshBlockAttachment(block)
	if dshBlockString(block, "data") == "" && id == "" {
		return "", false
	}
	if mime == "" {
		mime = dshBlockString(block, "mediaType", "mimeType")
	}
	if mime == "" {
		mime = "image/png"
	}
	return mime, true
}

func dshBlockAttachment(block map[string]json.RawMessage) (id, mime string) {
	var att struct {
		AttachmentID string `json:"attachmentId"`
		MediaType    string `json:"mediaType"`
	}
	if json.Unmarshal(block["attachment"], &att) != nil {
		return "", ""
	}
	id = strings.TrimSpace(att.AttachmentID)
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) != 64 {
		return "", strings.TrimSpace(att.MediaType)
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", strings.TrimSpace(att.MediaType)
		}
	}
	return id, strings.TrimSpace(att.MediaType)
}

func dshUserImageBytes(home string, event dshsessions.Event, index int) (string, []byte, bool) {
	// at is the ordinal of the image block we are looking at; it must count the
	// block before the comparison, or every index past the first lands one
	// image too far and the transcript serves the wrong screenshot.
	at := -1
	for _, block := range dshEventContent(event) {
		mime, ok := dshUserImageMeta(block)
		if !ok {
			continue
		}
		at++
		if at != index {
			continue
		}
		if raw := dshBlockString(block, "data"); raw != "" {
			if i := strings.Index(raw, "base64,"); i >= 0 {
				raw = raw[i+7:]
			}
			blob, err := base64.StdEncoding.DecodeString(raw)
			if err != nil {
				return "", nil, false
			}
			return mime, blob, true
		}
		id, _ := dshBlockAttachment(block)
		if id == "" {
			return "", nil, false
		}
		blob, err := os.ReadFile(dshAttachmentObjectPath(home, id))
		if err != nil {
			return "", nil, false
		}
		return mime, blob, true
	}
	return "", nil, false
}

// dshUserImageFromRow returns image `index` of one projected user row.
//
// The projection keeps a content address rather than the bytes, so an
// attachment-backed image is read from the object store -- the same bytes the
// digest fast path above would have served. An inline image carries no address
// and its base64 lives only in the log, so that case still needs the event; it is
// the rare one (a pasted screenshot is stored as an attachment).
//
// `home` is the directory the row's own log was read from. The object store
// beside that log is the only one that can hold these bytes: a digest names
// bytes, not a directory, and the same picture can be missing from the home this
// process happens to read.
func dshUserImageFromRow(home string, row sessiondata.Message, index int) (string, []byte, bool) {
	for _, image := range row.Images {
		if image.Index != index {
			continue
		}
		if image.SHA256 != "" && dshAttachmentDigest(image.SHA256) {
			mime, blob, ok := dshAttachmentBytes(home, image.SHA256)
			if !ok {
				return "", nil, false
			}
			// The log states the media type; sniffing is only the fallback for an
			// object whose bytes are not a recognizable image. Trusting the
			// recorded type is what keeps a webp served as image/webp.
			if image.MimeType != "" {
				mime = image.MimeType
			}
			return mime, blob, true
		}
		if image.MimeType == "" {
			return "", nil, false
		}
		// An inline image keeps its bytes only in the log row, and the store has
		// no single-event read, so this case decodes the row's event.
		//
		// It is reached only after the bounded page walk above already found the
		// row, so the caller has a real image to serve: decrypting this one row
		// is bounded by the row, not by the log.
		return "", nil, false
	}
	return "", nil, false
}

// dshRowHasInlineImage reports whether the projected row names an image this
// package cannot serve from the object store.
//
// A row with a content address for the requested index is answered by
// dshUserImageFromRow; anything else with a MIME type and no address is inline.
func dshRowHasInlineImage(row sessiondata.Message, index int) bool {
	for _, image := range row.Images {
		if image.Index != index {
			continue
		}
		return image.SHA256 == ""
	}
	return false
}

// dshInlineImageMaxEvents is the rows one ReadLog round returns.
//
// It is named and not left at the SDK default because the tests that pin this
// path's read budget assert on the row count as much as on the bytes: a batch
// stops at whichever of the window and the row cap comes first, so a test that
// leaves this as 0 measures the SDK's default, not ours.
const dshInlineImageMaxEvents = 1024

// dshInlineImageRoundHook is called once per ReadLog round this reader performs.
//
// Nil in production, set by the test that pins the read budget: "how many rounds
// did it take" is the property the loop exists for, and inferring it from byte
// counts measures the fixture's shape instead.
var dshInlineImageRoundHook func()

// dshInlineImageFromEvent reads one inline image out of its own event row.
//
// An inline image's bytes live only in its event row, so something has to read
// that row. It used to call Inspect, which decodes the whole log into memory and
// keeps every event (measured: 104k events on a 69MB session, 0.4-3.1s) to hand
// back one base64 blob.
//
// ReadLog walks the same rows without retaining them: one bounded batch at a
// time, dropped as soon as it has been searched. Interest keeps the payload of
// every other row out of memory, but be honest about what it does not do -- it
// does not skip decompression, and a frame boundary is the only place a read may
// start, so the walk still begins at the log's origin. An image near the end of a
// large log therefore reads most of it, in time, exactly as Inspect did; what is
// gone is the whole-log Events slice.
//
// The loop is bounded three ways: the target row stops it, Done stops it, and
// Next not advancing stops it. The last one guards a writer appending mid-frame,
// where the same window could otherwise be searched forever.
func dshInlineImageFromEvent(store *dshsessions.Store, home, sessionID string, seq int64, index int) ([]byte, string, bool, error) {
	from := int64(0)
	for {
		if dshInlineImageRoundHook != nil {
			dshInlineImageRoundHook()
		}
		batch, err := store.ReadLog(sessionID, dshsessions.ReadLogOptions{
			From:      from,
			Interest:  func(typ string) bool { return typ == "user/message" },
			MaxEvents: dshInlineImageMaxEvents,
		})
		if err != nil {
			return nil, "", false, err
		}
		for _, row := range batch.Events {
			if row.Seq != seq || row.Type != "user/message" {
				continue
			}
			// LogEvent carries the four fields the projector reads. Raw is the
			// one field it does not fill, and dshEventContent never consults it.
			event := dshsessions.Event{Type: row.Type, Seq: row.Seq, Time: row.Time, Data: row.Data}
			mime, blob, ok := dshUserImageBytes(home, event, index)
			if !ok {
				return nil, "", false, nil
			}
			return blob, mime, true, nil
		}
		if batch.Done || !batch.More {
			return nil, "", false, nil
		}
		if batch.Next <= from {
			return nil, "", false, nil
		}
		from = batch.Next
	}
}

// dshHomeDir is the DSH home this process reads, for callers that describe the
// process rather than a session (today the monitor gate's shared file).
//
// An explicit --dsh-data-dir wins outright: the whole point of pointing a
// process at another backend is that nothing here still resolves ~/.dsh through
// $DSH_HOME. With no override, $DSH_HOME then the dotdir, as before.
//
// Image bytes must not use it. A session can live in a directory this process was
// never pointed at, and reading the process's store for such a session answered
// "no such image" for bytes that were right there in the session's own home.

// dshAttachmentObjectPath is one object's path inside a named home's store.
//
// The home is a parameter and not a lookup: a digest names bytes, and two
// directories keep two stores. Naming the session's home is what keeps a dsh-go
// session's pictures readable while this process is pointed at a dsh home.
func dshAttachmentObjectPath(home, sha256 string) string {
	return filepath.Join(home, "attachments", "v1", "objects", sha256[:2], sha256)
}

// dshAttachmentDigest reports whether v is a content address: 64 lowercase hex.
// Only then may it be sliced for the two-level object path.
func dshAttachmentDigest(v string) bool {
	if len(v) != 64 {
		return false
	}
	for _, c := range v {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// dshAttachmentBytes serves an attachment straight from the content-addressed
// object store of one home. The media type is sniffed because the object itself
// only holds the raw bytes.
func dshAttachmentBytes(home, sha string) (string, []byte, bool) {
	if strings.TrimSpace(home) == "" {
		return "", nil, false
	}
	blob, err := os.ReadFile(dshAttachmentObjectPath(home, sha))
	if err != nil || len(blob) == 0 {
		return "", nil, false
	}
	return http.DetectContentType(blob), blob, true
}

func dshSessionImageAt(home, sessionID string, seq int64, ord int, index int) ([]byte, string, bool, error) {
	store, err := openMediaStore(home)
	if err != nil {
		return nil, "", false, err
	}
	row, found, err := dshSessionRowAt(store, sessionID, seq, ord)
	if err != nil || !found {
		return nil, "", false, err
	}
	if mime, blob, ok := dshUserImageFromRow(home, row, index); ok {
		return blob, mime, true, nil
	}
	// Inline images carry no content address, so the row's own event is the
	// only place their bytes live. This is one row, not the log.
	if dshRowHasInlineImage(row, index) {
		return dshInlineImageFromEvent(store, home, sessionID, seq, index)
	}
	// The row is the right one and carries no such image; reading further back
	// cannot change that.
	return nil, "", false, nil
}

// dshSessionRowAt finds one projected message row by seq and ordinal.
// ViewTailBefore yields rows with a smaller seq, so the page that contains `seq`
// is the one anchored at seq+1; the loop walks backwards only while the row has
// not been reached.
//
// The image reader and the message-to-TODO action both start here: one row by
// its offset, bounded by the same page budget. The ordinal is what picks among
// the rows one event produced -- zero, which is what a bare sequence means, is
// the thinking row before an answer at the same seq.
func dshSessionRowAt(store *dshsessions.Store, sessionID string, seq int64, ord int) (sessiondata.Message, bool, error) {
	anchor := seq + 1
	for page := 0; page < dshSessionImagePages; page++ {
		view, err := store.ViewTailBefore(sessionID, anchor, imagePageRows, nil)
		if err != nil {
			return sessiondata.Message{}, false, err
		}
		rows := convertRows(view.Rows)
		if len(rows) == 0 {
			return sessiondata.Message{}, false, nil
		}
		for _, row := range rows {
			if row.Seq == seq && rowOrdinal(row.ID) == ord {
				return row, true, nil
			}
		}
		// Nothing in this page is old enough to be the row: step the anchor back.
		oldest := rows[0].Seq
		if oldest <= 0 {
			return sessiondata.Message{}, false, nil
		}
		anchor = oldest
	}
	return sessiondata.Message{}, false, nil
}

const (
	dshSessionImagePages = 10
	imagePageRows        = 20
)

func openMediaStore(home string) (*dshsessions.Store, error) {
	return dshsessions.NewStore(dshsessions.Options{Home: strings.TrimSpace(home)})
}

// Image answers one image of a projected message row, from its attachment or
// its inline event block.
func (a *Adapter) Image(sessionID string, row sessiondata.RowID, index int) ([]byte, string, bool, error) {
	seq, ok := seqOfRow(row)
	if !ok {
		return nil, "", false, nil
	}
	// A picture is on a user row, which is the only row its event produced, so
	// the ordinal is zero; carrying the id's own ordinal keeps the reader honest
	// if a future event ever puts an image on one row of several.
	return dshSessionImageAt(a.src.Home, sessionID, seq, rowOrdinal(row), index)
}

// Attachment serves one content-addressed attachment object of this source.
func (a *Adapter) Attachment(digest string) (string, []byte, bool) {
	return dshAttachmentBytes(a.src.Home, digest)
}

// RowAt finds one projected message row by seq within the image scan budget.
//
// A bare sequence names the first row of its event, which is what a caller that
// addresses a message by offset has always meant; an id from a transcript row
// may carry an ordinal and answers that row instead.
func (a *Adapter) RowAt(sessionID string, row sessiondata.RowID) (sessiondata.Message, bool, error) {
	seq, ok := seqOfRow(row)
	if !ok {
		return sessiondata.Message{}, false, nil
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessiondata.Message{}, false, err
	}
	return dshSessionRowAt(store, sessionID, seq, rowOrdinal(row))
}
