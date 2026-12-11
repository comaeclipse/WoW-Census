package receive

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"wowcensus.io/go-site/internal/ingest/staging"
)

var saveHeader = regexp.MustCompile(`(?m)^\s*(WoWCensusDB|MarketLensDB|ClassicPlus_Database)\s*=\s*\{`)

func looksLikeSave(b []byte) bool {
	return len(b) > 0 && !bytes.ContainsRune(b, 0) && saveHeader.Match(b[:min(65536, len(b))])
}
func (s *Server) submitDiscord(ctx context.Context, in Interaction) (string, error) {
	id := ""
	for _, o := range in.Data.Options {
		if o.Name == "file" {
			id = o.Value
		}
	}
	att, ok := in.Data.Resolved.Attachments[id]
	if !ok {
		return "Attach your save file to /submit.", nil
	}
	original := att.Filename
	isZip := strings.HasSuffix(strings.ToLower(original), ".zip")
	if !isZip && !strings.HasSuffix(strings.ToLower(original), ".lua") {
		return `Send a .lua file or a .zip of them. Your save is in WTF\Account\<ACCOUNT>\SavedVariables\WoWCensus.lua.`, nil
	}
	if att.Size > MaxFile {
		return "That file is over 25 MB.", nil
	}
	author := in.User.ID
	if in.Member.User.ID != "" {
		author = in.Member.User.ID
	}
	index, e := staging.Open(s.Files.Root + "/discord-index")
	if e != nil {
		return "Storage is unavailable right now. Try again later.", nil
	}
	userKey := staging.Hash([]byte(author))
	now := time.Now().UTC()
	hour := now.Unix() / 3600
	used := 0
	for _, h := range []int64{hour - 1, hour} {
		q, e := staging.Open(index.Root + "/hours/" + userKey + "/" + strconv.FormatInt(h, 10))
		if e != nil {
			return "Storage is unavailable right now. Try again later.", nil
		}
		if e = q.Walk(func(key string) error {
			v, e := q.Read(key)
			if e != nil {
				return e
			}
			if v.UploadedAt.Unix() > now.Unix()-3600 {
				used++
			}
			return nil
		}); e != nil {
			return "Storage is unavailable right now. Try again later.", nil
		}
	}
	allowance := 10 - used
	if allowance <= 0 {
		return "You have sent 10 files in the last hour. Try again later.", nil
	}
	u, e := url.Parse(att.URL)
	if e != nil || u.Scheme != "https" || u.User != nil || (u.Hostname() != "cdn.discordapp.com" && u.Hostname() != "media.discordapp.net") {
		return "Could not download the file from Discord. Try again.", nil
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, att.URL, nil)
	if e != nil {
		return "Could not download the file from Discord. Try again.", nil
	}
	resp, e := s.client().Do(req)
	if e != nil {
		return "Could not download the file from Discord. Try again.", nil
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, MaxFile+1))
	resp.Body.Close()
	if e != nil || resp.StatusCode != 200 || len(b) > MaxFile {
		return "Could not download the file from Discord. Try again.", nil
	}
	type file struct {
		name string
		data []byte
	}
	files := []file{}
	notes := []string{}
	if isZip {
		z, e := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if e != nil {
			return "That zip file could not be opened.", nil
		}
		var total int64
		for _, f := range z.File[:min(len(z.File), 1000)] {
			normalized := strings.ReplaceAll(f.Name, `\`, "/")
			name := path.Base(normalized)
			if strings.HasSuffix(normalized, "/") || strings.Contains(normalized, "__MACOSX/") || strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".lua") {
				continue
			}
			if len(files) >= 10 {
				notes = append(notes, fmt.Sprintf("Skipped `%s`: too many files in one zip.", name))
				continue
			}
			if f.Flags&1 != 0 {
				notes = append(notes, fmt.Sprintf("Skipped `%s`: password protected.", name))
				continue
			}
			r, e := f.Open()
			if e != nil {
				notes = append(notes, fmt.Sprintf("Skipped `%s`: could not be unzipped.", name))
				continue
			}
			limit := min(int64(100<<20), int64(200<<20)-total)
			data, e := io.ReadAll(io.LimitReader(r, limit+1))
			r.Close()
			if e != nil {
				notes = append(notes, fmt.Sprintf("Skipped `%s`: could not be unzipped.", name))
				continue
			}
			if int64(len(data)) > limit {
				notes = append(notes, fmt.Sprintf("Skipped `%s`: over 100 MB unzipped.", name))
				continue
			}
			total += int64(len(data))
			files = append(files, file{name, data})
		}
		if len(files) == 0 && len(notes) == 0 {
			notes = append(notes, "No .lua files in that zip.")
		}
	} else {
		files = append(files, file{original, b})
	}
	stored := 0
	// Index lock covers de-duplication and durable acceptance across receiver processes.
	e = index.WithKeyLock(staging.Hash([]byte("accept")), func() error {
		used = 0
		for _, h := range []int64{hour - 1, hour} {
			q, e := staging.Open(index.Root + "/hours/" + userKey + "/" + strconv.FormatInt(h, 10))
			if e != nil {
				return e
			}
			if e = q.Walk(func(key string) error {
				v, e := q.Read(key)
				if e != nil {
					return e
				}
				if v.UploadedAt.Unix() > now.Unix()-3600 {
					used++
				}
				return nil
			}); e != nil {
				return e
			}
		}
		allowance = 10 - used
		if allowance <= 0 {
			notes = []string{"You have sent 10 files in the last hour. Try again later."}
			return nil
		}
		for _, f := range files {
			if !looksLikeSave(f.data) {
				notes = append(notes, fmt.Sprintf("`%s` does not look like a WoW Census save (no WoWCensusDB, MarketLensDB or ClassicPlus_Database in it).", f.name))
				continue
			}
			if stored >= allowance {
				notes = append(notes, fmt.Sprintf("Skipped `%s`: hourly limit of 10 files reached.", f.name))
				continue
			}
			hash := md5.Sum(f.data)
			digest := hex.EncodeToString(hash[:])
			entry := staging.Submission{Source: "discord-md5", ID: digest, Edition: "unclassified", Kind: "discord_index_v1", Filename: f.name, Author: author, UploadedAt: now, Payload: []byte(digest)}
			_, e := index.Read(entry.Key())
			if e == nil {
				notes = append(notes, fmt.Sprintf("Already have `%s` (MD5 `%s`).", f.name, digest))
				continue
			}
			if !errors.Is(e, os.ErrNotExist) {
				return e
			}
			if _, e = s.keep("discord", f.name, author, f.data); e != nil {
				notes = append(notes, fmt.Sprintf("Could not save `%s`. Try again later.", f.name))
				continue
			}
			if _, e = index.Put(entry); e != nil {
				return e
			}
			q, e := staging.Open(index.Root + "/hours/" + userKey + "/" + strconv.FormatInt(hour, 10))
			if e != nil {
				return e
			}
			if _, e = q.Put(entry); e != nil {
				return e
			}
			stored++
			size := fmt.Sprintf("%.1f", float64(len(f.data))/1024)
			parts := strings.Split(size, ".")
			whole := parts[0]
			for i := len(whole) - 3; i > 0; i -= 3 {
				whole = whole[:i] + "," + whole[i:]
			}
			size = whole + "." + parts[1]
			notes = append(notes, fmt.Sprintf("Received `%s` (%s KB, MD5 `%s`).", f.name, size, digest))
		}
		return nil
	})
	if e != nil {
		return "Something went wrong storing your file. Try again later.", nil
	}
	if stored > 0 {
		notes = append(notes, "Thanks for contributing to WoWCensus!")
	}
	message := strings.Join(notes, "\n")
	if len(message) > 1900 {
		message = message[:1900] + "\n…"
	}
	return message, nil
}

// Discord's PHP webhook used json_encode's default ASCII/slash escaping.
func discordJSON(v any) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)
	raw := strings.TrimSuffix(b.String(), "\n")
	var out strings.Builder
	for _, r := range raw {
		switch {
		case r == '/':
			out.WriteString(`\/`)
		case r > 0xffff:
			x := r - 0x10000
			fmt.Fprintf(&out, `\u%04x\u%04x`, 0xd800+(x>>10), 0xdc00+(x&1023))
		case r > 127:
			fmt.Fprintf(&out, `\u%04x`, r)
		default:
			out.WriteRune(r)
		}
	}
	return []byte(out.String())
}
