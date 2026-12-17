package adapter

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Image answers one image of one row: the picture a user message carried.
//
// A Codex transcript row names its images by ordinal within the message (the
// neutral meaning), while the item store addresses one image by its position in
// the message's content list. This read translates the one into the other and
// asks the store for the bytes, which a page does not carry (`deferImages`).
func (a *Adapter) Image(sessionID string, row sessiondata.RowID, index int) ([]byte, string, bool, error) {
	if index < 0 || strings.TrimSpace(string(row)) == "" || strings.TrimSpace(a.src.Home) == "" {
		return nil, "", false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), transcriptRPCTimeout)
	defer cancel()
	client, err := appserver.Dial(ctx, a.src.Home)
	if err != nil {
		return nil, "", false, nil
	}
	defer client.Close()
	thread, err := client.ReadThread(ctx, sessionID)
	if err != nil || codexHistoryIsLegacy(thread.HistoryMode) {
		return nil, "", false, nil
	}
	entry, ok := scanThreadItem(ctx, client, sessionID, string(row))
	if !ok {
		return nil, "", false, nil
	}
	refs := codexsessions.UserImageRefs(entry.Item)
	if index >= len(refs) {
		return nil, "", false, nil
	}
	ref := refs[index]
	// A message can name its picture by file instead of by bytes (`localImage`):
	// Codex keeps that path as it was given, so the file on this host is the
	// picture. A path that is gone is "not found", not an error.
	if ref.URL == "" && ref.Path != "" {
		blob, mime, ok := readLocalImage(ref.Path)
		return blob, mime, ok, nil
	}
	url := ref.URL
	if url == "" {
		// The page deferred the bytes; this one image is asked for on its own.
		url, err = client.ThreadImagesRead(ctx, sessionID, entry.TurnID, string(row), ref.ContentIndex)
		if err != nil || strings.TrimSpace(url) == "" {
			return nil, "", false, nil
		}
	}
	mime, blob, ok := decodeDataURL(url)
	if !ok {
		return nil, "", false, nil
	}
	return blob, mime, true, nil
}

// readLocalImage reads one picture a message attached by path.
//
// The bound is a read guard, not a protocol limit: a message that names a file
// names one picture, and a transcript read must not pull a whole disk image into
// memory. The media type comes from the extension, then from the bytes.
func readLocalImage(path string) ([]byte, string, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxLocalImageBytes {
		return nil, "", false
	}
	blob, err := os.ReadFile(path)
	if err != nil {
		return nil, "", false
	}
	mime := imageMimeForPath(path)
	if mime == "" {
		mime = http.DetectContentType(blob)
	}
	if !strings.HasPrefix(mime, "image/") {
		return nil, "", false
	}
	return blob, mime, true
}

// maxLocalImageBytes bounds one picture read from a path a message named.
const maxLocalImageBytes = 64 << 20

// imageMimeForPath is the media type the file extension claims, or empty.
func imageMimeForPath(path string) string {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(path))) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	}
	return ""
}

// Attachment answers a content-addressed attachment object. A Codex transcript
// carries no attachment store: its pictures are data URLs inside the item store
// and are read through Image, so nothing resolves by digest.
func (a *Adapter) Attachment(string) (string, []byte, bool) {
	return "", nil, false
}

// RowAt answers one row by its identity: the neutral row the transcript would
// draw for that item, so a caller that holds a row id can ask what kind of row
// it is without reading the whole page.
func (a *Adapter) RowAt(sessionID string, row sessiondata.RowID) (sessiondata.Message, bool, error) {
	if strings.TrimSpace(string(row)) == "" || strings.TrimSpace(a.src.Home) == "" {
		return sessiondata.Message{}, false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), transcriptRPCTimeout)
	defer cancel()
	client, err := appserver.Dial(ctx, a.src.Home)
	if err != nil {
		return sessiondata.Message{}, false, nil
	}
	defer client.Close()
	thread, err := client.ReadThread(ctx, sessionID)
	if err != nil || codexHistoryIsLegacy(thread.HistoryMode) {
		return sessiondata.Message{}, false, nil
	}
	entry, ok := scanThreadItem(ctx, client, sessionID, string(row))
	if !ok {
		return sessiondata.Message{}, false, nil
	}
	mapped := codexsessions.MapThreadItems([]codexsessions.ThreadItemRow{{
		TurnID: entry.TurnID, Item: entry.Item, StartedAtMs: millis(entry.StartedAtMs), CompletedAtMs: millis(entry.CompletedAtMs),
	}}, 0)
	if len(mapped) == 0 {
		return sessiondata.Message{}, false, nil
	}
	msg := mapped[0]
	if msg.Time > 0 {
		msg.Seq = msg.Time
	}
	return msg, true, nil
}

// scanThreadItem finds one item of a thread by its id.
//
// The item store is paged; a row the pane drew came from the end of this same
// history, so a bounded backward scan reaches it without indexing the thread.
func scanThreadItem(ctx context.Context, client *appserver.Client, sessionID, itemID string) (appserver.ItemEntry, bool) {
	cursor := ""
	for page := 0; page < toolPartScanPages; page++ {
		items, err := client.ThreadItemsList(ctx, sessionID, appserver.ThreadItemsParams{
			Cursor: cursor, Limit: toolPartScanItems, SortDirection: "desc", DeferImages: true,
		})
		if err != nil {
			return appserver.ItemEntry{}, false
		}
		for _, entry := range items.Data {
			if itemIDOf(entry.Item) == itemID {
				return entry, true
			}
		}
		if items.NextCursor == "" {
			break
		}
		cursor = items.NextCursor
	}
	return appserver.ItemEntry{}, false
}

// itemIDOf reads the id out of one item payload.
func itemIDOf(raw json.RawMessage) string {
	var head struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &head) != nil {
		return ""
	}
	return strings.TrimSpace(head.ID)
}

func millis(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

// decodeDataURL splits a `data:<mime>;base64,<payload>` URL into its bytes and
// media type. A URL that is not a base64 data URL is not a picture this reader
// can serve.
func decodeDataURL(url string) (string, []byte, bool) {
	url = strings.TrimSpace(url)
	if !strings.HasPrefix(url, "data:") {
		return "", nil, false
	}
	header, payload, ok := strings.Cut(url[len("data:"):], ",")
	if !ok {
		return "", nil, false
	}
	meta, encoding, hasEncoding := strings.Cut(header, ";")
	if !hasEncoding || !strings.EqualFold(strings.TrimSpace(encoding), "base64") {
		return "", nil, false
	}
	blob, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return "", nil, false
	}
	mime := strings.TrimSpace(meta)
	if mime == "" {
		mime = "image/png"
	}
	return mime, blob, true
}
