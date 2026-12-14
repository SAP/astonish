package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/genai"
)

// Match Chat's ten 10 MiB files, allowing base64 and JSON framing.
func decodeBotAttachmentRequest(w http.ResponseWriter, r *http.Request, out any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 140<<20)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		botHTTPError(w, store.ErrBotInvalid)
		return false
	}
	if err := d.Decode(new(any)); err != io.EOF {
		botHTTPError(w, store.ErrBotInvalid)
		return false
	}
	return true
}

func validateBotAttachments(atts []ChatAttachment) ([]store.ChatFile, error) {
	if len(atts) > 10 {
		return nil, store.ErrBotInvalid
	}
	for _, a := range atts {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(a.Data))
		if err != nil || len(raw) == 0 || len(raw) > 10<<20 || strings.TrimSpace(a.Filename) == "" || strings.TrimSpace(a.MimeType) == "" {
			return nil, store.ErrBotInvalid
		}
	}
	return chatFilesFromAttachments(atts), nil
}

func botAttachmentContent(text string, files []store.ChatFile) *genai.Content {
	atts := make([]ChatAttachment, 0, len(files))
	var documents []string
	for _, f := range files {
		// Complete UTF-8 text documents are given to the agent verbatim as text,
		// so every provider and budget estimator treats them as ordinary input.
		if body, ok := botTextAttachment(f); ok {
			name := strings.TrimSpace(f.Filename)
			if name == "" {
				name = "attachment"
			}
			documents = append(documents, "[Attached file: "+name+" ("+f.MimeType+")]\n"+body+"\n[End of attached file: "+name+"]")
			continue
		}
		atts = append(atts, ChatAttachment{Filename: f.Filename, MimeType: f.MimeType, Data: base64.StdEncoding.EncodeToString(f.Data)})
	}
	if len(documents) > 0 {
		text = strings.TrimSpace(text + "\n\n" + strings.Join(documents, "\n\n"))
	}
	return studioUserContent(text, atts)
}

func botTextAttachment(f store.ChatFile) (string, bool) {
	media, params, err := mime.ParseMediaType(f.MimeType)
	if err != nil || len(f.Data) == 0 || !utf8.Valid(f.Data) || bytes.IndexByte(f.Data, 0) >= 0 {
		return "", false
	}
	if charset := strings.ToLower(params["charset"]); charset != "" && charset != "utf-8" && charset != "us-ascii" {
		return "", false
	}
	if !strings.HasPrefix(media, "text/") && media != "application/json" && media != "application/xml" {
		return "", false
	}
	return string(f.Data), true
}
