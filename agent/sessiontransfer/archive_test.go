package sessiontransfer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/xhd2015/agent-pro/agent/dsh/sessionformat"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testLog builds one DSH session log (in the requested encoding) from a header
// and event JSON lines.
func testLog(t *testing.T, encoding string, header sessionformat.Header, eventLines ...string) []byte {
	t.Helper()
	headerLine, err := sessionformat.EncodeHeader(header)
	if err != nil {
		t.Fatalf("sessionformat.EncodeHeader: %v", err)
	}
	lines := make([][]byte, 0, len(eventLines))
	for _, line := range eventLines {
		lines = append(lines, []byte(line))
	}
	out, err := sessionformat.EncodeLogLines(headerLine, lines, encoding)
	if err != nil {
		t.Fatalf("sessionformat.EncodeLogLines: %v", err)
	}
	return out
}

func testHeader(id, cwd string) sessionformat.Header {
	return sessionformat.Header{Type: "session", Version: 4, ID: id, CreatedAt: 1700000000000, Cwd: cwd, IsSeeded: true}
}

// testEventLine renders one event line the way a session store writes it.
func testEventLine(t *testing.T, typ string, seq int64, data any) string {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal data: %v", err)
	}
	line, err := json.Marshal(sessionformat.Event{Type: typ, Seq: seq, Time: 1700000000000 + seq, Data: raw})
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	return string(line)
}

// sampleManifest builds one valid manifest + log + attachment object.
func sampleManifest(t *testing.T) (manifest Manifest, logBytes []byte, objects []AttachmentObject, attachmentID string) {
	t.Helper()
	image := []byte("attachment bytes for the transfer test")
	sum := sha256.Sum256(image)
	attachmentID = "sha256:" + hex.EncodeToString(sum[:])
	header := testHeader("session-abc", "/tmp/proj")
	logBytes = testLog(t, "zstd", header,
		testEventLine(t, "turn/start", 0, map[string]any{"turn": 1}),
		testEventLine(t, "tool/result", 1, map[string]any{"turn": 1, "step": 1, "message": map[string]any{
			"role": "tool", "content": []any{map[string]any{"type": "text", "text": "ref " + attachmentID}},
		}}),
	)
	headerLine, err := sessionformat.EncodeHeader(header)
	if err != nil {
		t.Fatalf("sessionformat.EncodeHeader: %v", err)
	}
	manifest = Manifest{
		Format:          FormatV1,
		Compression:     CompressionGzip,
		Encoding:        "zstd",
		SourceSessionID: "session-abc",
		SourceCwd:       "/tmp/proj",
		LastSeq:         1,
		Header:          headerLine,
		Attachments:     []Attachment{{ID: attachmentID, Size: int64(len(image))}},
	}
	objects = []AttachmentObject{{ID: attachmentID, Data: image}}
	return manifest, logBytes, objects, attachmentID
}

func TestArchiveIsDeterministicAndRoundTrips(t *testing.T) {
	manifest, logBytes, objects, attachmentID := sampleManifest(t)
	image := objects[0].Data

	var first bytes.Buffer
	size, digest, err := EncodeArchive(&first, manifest, logBytes, objects)
	if err != nil {
		t.Fatalf("EncodeArchive: %v", err)
	}
	if size != int64(first.Len()) {
		t.Fatalf("size = %d, want %d", size, first.Len())
	}
	sum := sha256.Sum256(first.Bytes())
	if hex.EncodeToString(sum[:]) != digest {
		t.Fatalf("sha = %s, want the bytes' digest", digest)
	}
	// Encoding again (attachments handed in the other order) is byte identical.
	reversed := []AttachmentObject{{ID: objects[0].ID, Data: objects[0].Data}}
	var second bytes.Buffer
	if _, digest2, err := EncodeArchive(&second, manifest, logBytes, reversed); err != nil {
		t.Fatalf("second EncodeArchive: %v", err)
	} else if digest2 != digest || !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("the same archive content encoded to different bytes")
	}

	decoded, err := DecodeArchive(bytes.NewReader(first.Bytes()))
	if err != nil {
		t.Fatalf("DecodeArchive: %v", err)
	}
	if decoded.Manifest.Format != FormatV1 || decoded.Manifest.Compression != CompressionGzip {
		t.Fatalf("decoded manifest = %+v", decoded.Manifest)
	}
	if decoded.Manifest.SourceSessionID != manifest.SourceSessionID || decoded.Manifest.SourceCwd != manifest.SourceCwd {
		t.Fatalf("decoded manifest source = %s / %s", decoded.Manifest.SourceSessionID, decoded.Manifest.SourceCwd)
	}
	if decoded.Manifest.LastSeq != manifest.LastSeq {
		t.Fatalf("decoded lastSeq = %d, want %d", decoded.Manifest.LastSeq, manifest.LastSeq)
	}
	if !bytes.Equal(decoded.Log, logBytes) {
		t.Fatal("decoded log differs from the encoded log")
	}
	if len(decoded.Attachments) != 1 || decoded.Attachments[0].ID != attachmentID || !bytes.Equal(decoded.Attachments[0].Data, image) {
		t.Fatalf("decoded attachments = %+v", decoded.Attachments)
	}
	if _, err := decoded.Manifest.HeaderValue(); err != nil {
		t.Fatalf("HeaderValue: %v", err)
	}
}

// writeTarGz builds an arbitrary tar.gz from entries, for the invalid cases.
func writeTarGz(t *testing.T, entries []struct {
	name string
	data []byte
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, entry := range entries {
		if err := tw.WriteHeader(&tar.Header{
			Name: entry.name, Mode: 0o600, Size: int64(len(entry.data)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("tar header: %v", err)
		}
		if _, err := tw.Write(entry.data); err != nil {
			t.Fatalf("tar write: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestArchiveValidationRefusesBrokenArchives(t *testing.T) {
	manifest, logBytes, objects, attachmentID := sampleManifest(t)
	validManifest, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	hexID := strings.TrimPrefix(attachmentID, "sha256:")
	entry := func(name string, data []byte) struct {
		name string
		data []byte
	} {
		return struct {
			name string
			data []byte
		}{name: name, data: data}
	}
	good := []struct {
		name string
		data []byte
	}{
		entry(manifestName, validManifest),
		entry(logName, logBytes),
		entry(attachmentsDir+hexID, objects[0].Data),
	}
	if _, err := DecodeArchive(bytes.NewReader(writeTarGz(t, good))); err != nil {
		t.Fatalf("baseline archive: %v", err)
	}
	manifestWith := func(mutate func(*Manifest)) []byte {
		copied := manifest
		copied.Attachments = append([]Attachment(nil), manifest.Attachments...)
		copied.MissingAttachments = append([]string(nil), manifest.MissingAttachments...)
		mutate(&copied)
		raw, err := json.Marshal(copied)
		if err != nil {
			t.Fatalf("marshal manifest: %v", err)
		}
		return raw
	}
	entryList := func(items ...struct {
		name string
		data []byte
	}) []struct {
		name string
		data []byte
	} {
		return items
	}
	cases := map[string][]byte{
		"not gzip":                 []byte("this is not a gzip stream"),
		"manifest missing":         writeTarGz(t, entryList(entry(logName, logBytes))),
		"log missing":              writeTarGz(t, entryList(entry(manifestName, validManifest))),
		"unexpected entry":         writeTarGz(t, entryList(entry(manifestName, validManifest), entry(logName, logBytes), entry("notes.txt", []byte("hi")))),
		"path traversal entry":     writeTarGz(t, entryList(entry(manifestName, validManifest), entry(logName, logBytes), entry("attachments/../escape", []byte("hi")))),
		"duplicate manifest":       writeTarGz(t, entryList(entry(manifestName, validManifest), entry(logName, logBytes), entry(manifestName, validManifest))),
		"attachment absent":        writeTarGz(t, entryList(entry(manifestName, validManifest), entry(logName, logBytes))),
		"unlisted attachment":      writeTarGz(t, good[:2]),
		"attachment content wrong": writeTarGz(t, entryList(entry(manifestName, validManifest), entry(logName, logBytes), entry(attachmentsDir+hexID, []byte("tampered")))),
		"bad format":               writeTarGz(t, entryList(entry(manifestName, manifestWith(func(m *Manifest) { m.Format = "v0" })), entry(logName, logBytes), entry(attachmentsDir+hexID, objects[0].Data))),
		"bad compression":          writeTarGz(t, entryList(entry(manifestName, manifestWith(func(m *Manifest) { m.Compression = "zstd" })), entry(logName, logBytes), entry(attachmentsDir+hexID, objects[0].Data))),
		"bad encoding":             writeTarGz(t, entryList(entry(manifestName, manifestWith(func(m *Manifest) { m.Encoding = "jsonl.gzip" })), entry(logName, logBytes), entry(attachmentsDir+hexID, objects[0].Data))),
		"bad header":               writeTarGz(t, entryList(entry(manifestName, manifestWith(func(m *Manifest) { m.Header = json.RawMessage(`{"type":"not-session"}`) })), entry(logName, logBytes), entry(attachmentsDir+hexID, objects[0].Data))),
		"header id mismatch":       writeTarGz(t, entryList(entry(manifestName, manifestWith(func(m *Manifest) { m.SourceSessionID = "session-somebody-else" })), entry(logName, logBytes), entry(attachmentsDir+hexID, objects[0].Data))),
		"bad attachment id":        writeTarGz(t, entryList(entry(manifestName, manifestWith(func(m *Manifest) { m.Attachments[0].ID = "sha256:zz" })), entry(logName, logBytes), entry(attachmentsDir+hexID, objects[0].Data))),
		"attachment size mismatch": writeTarGz(t, entryList(entry(manifestName, manifestWith(func(m *Manifest) { m.Attachments[0].Size++ })), entry(logName, logBytes), entry(attachmentsDir+hexID, objects[0].Data))),
		"relative source cwd":      writeTarGz(t, entryList(entry(manifestName, manifestWith(func(m *Manifest) { m.SourceCwd = "relative" })), entry(logName, logBytes), entry(attachmentsDir+hexID, objects[0].Data))),
		"manifest not json":        writeTarGz(t, entryList(entry(manifestName, []byte("{not json")), entry(logName, logBytes), entry(attachmentsDir+hexID, objects[0].Data))),
	}
	for name, archive := range cases {
		if _, err := DecodeArchive(bytes.NewReader(archive)); !errors.Is(err, ErrArchiveInvalid) {
			t.Errorf("%s: err = %v, want ErrArchiveInvalid", name, err)
		}
	}
}

func TestReadManifestAndDefaultImportCwd(t *testing.T) {
	manifest, logBytes, objects, _ := sampleManifest(t)
	path := filepath.Join(t.TempDir(), "sample.tar.gz")
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, _, err := EncodeArchive(file, manifest, logBytes, objects); err != nil {
		t.Fatalf("EncodeArchive: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	read, err := ReadManifest(path)
	if err != nil {
		t.Fatalf("ReadManifest: %v", err)
	}
	if read.SourceSessionID != manifest.SourceSessionID || read.SourceCwd != manifest.SourceCwd {
		t.Fatalf("manifest = %+v", read)
	}
	cwd, ok, err := DefaultImportCwd(path)
	if err != nil || !ok || cwd != "/tmp/proj" {
		t.Fatalf("DefaultImportCwd = %q, %v, %v", cwd, ok, err)
	}
	if _, err := ReadManifest(filepath.Join(t.TempDir(), "missing.tar.gz")); !errors.Is(err, ErrPathInvalid) {
		t.Fatalf("missing archive = %v, want ErrPathInvalid", err)
	}
	garbage := filepath.Join(t.TempDir(), "garbage.tar.gz")
	if err := os.WriteFile(garbage, []byte("nope"), 0o600); err != nil {
		t.Fatalf("write garbage: %v", err)
	}
	if _, err := ReadManifest(garbage); !errors.Is(err, ErrArchiveInvalid) {
		t.Fatalf("garbage archive = %v, want ErrArchiveInvalid", err)
	}
	if _, _, err := DefaultImportCwd(garbage); !errors.Is(err, ErrArchiveInvalid) {
		t.Fatalf("DefaultImportCwd garbage = %v, want ErrArchiveInvalid", err)
	}
	_ = context.Background()
}
