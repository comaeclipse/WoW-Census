package web

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// discord-interactions.php: /submit <file> stores a WoW Census, MarketLens or ClassicPlus save
// (or the .lua files in a .zip) in DISCORD_SUBMIT_DIR, indexed in submissions.jsonl.

const (
	dsMaxBytes         = 25 << 20
	dsMaxUnzipped      = 100 << 20
	dsMaxUnzippedTotal = 200 << 20
	dsZipMaxEntries    = 1000
	dsPerHour          = 10
)

var (
	reDsSave    = regexp.MustCompile(`(?m)^\s*(WoWCensusDB|MarketLensDB|ClassicPlus_Database)\s*=\s*\{`)
	reDsClean   = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	reDsLua     = regexp.MustCompile(`(?i)\.lua\z`)
	reDsZip     = regexp.MustCompile(`(?i)\.zip\z`)
	reDsHexKey  = regexp.MustCompile(`(?i)\A[0-9a-f]{64}\z`)
	reDsHexSig  = regexp.MustCompile(`(?i)\A[0-9a-f]{128}\z`)
	reDsWhoSafe = regexp.MustCompile(`[^A-Za-z0-9._-]`)
	dsLock      sync.Mutex
)

func dsJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	b, _ := json.Marshal(v)
	_, _ = w.Write(b)
}

func dsClean(v string, max int) string {
	v = strings.Trim(reDsClean.ReplaceAllString(v, "_"), "._-")
	if len(v) > max {
		v = v[:max]
	}
	return v
}

func dsTargetName(original, username string, t time.Time) string {
	stem := dsClean(reDsLua.ReplaceAllString(original, ""), 80)
	if stem == "" {
		stem = "save"
	}
	user := dsClean(username, 32)
	if user == "" {
		user = "unknown"
	}
	return stem + "-" + user + "-" + t.UTC().Format("20060102-150405") + ".lua"
}

func dsIndex(dir string) []map[string]any {
	f, err := os.Open(filepath.Join(dir, "submissions.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var rows []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var row map[string]any
		if json.Unmarshal(sc.Bytes(), &row) == nil && row != nil {
			rows = append(rows, row)
		}
	}
	return rows
}

func dsLooksLikeSave(head []byte) bool {
	if len(head) == 0 || bytes.IndexByte(head, 0) >= 0 {
		return false
	}
	return reDsSave.Match(head)
}

func dsDownload(ctx context.Context, raw string) []byte {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || (strings.ToLower(u.Hostname()) != "cdn.discordapp.com" && strings.ToLower(u.Hostname()) != "media.discordapp.net") {
		return nil
	}
	client := &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, dsMaxBytes+1))
	if err != nil || len(body) > dsMaxBytes {
		return nil
	}
	return body
}

func dsReply(appID, token, message string) {
	payload, _ := json.Marshal(map[string]any{"content": message, "allowed_mentions": map[string]any{"parse": []string{}}})
	req, _ := http.NewRequest(http.MethodPatch, "https://discord.com/api/v10/webhooks/"+url.PathEscape(appID)+"/"+url.PathEscape(token)+"/messages/@original", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "DiscordBot (https://wowcensus.io, 1.0)")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		log.Printf("discord: reply failed: %v", err)
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		log.Printf("discord: reply failed: HTTP %d", resp.StatusCode)
	}
}

// dsScan is the file's MD5, or "" when it is not a save.
func dsScan(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := md5.New()
	head := make([]byte, 65536)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	if !dsLooksLikeSave(head) {
		return ""
	}
	h.Write(head)
	buf := make([]byte, 1<<20)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			if bytes.IndexByte(buf[:n], 0) >= 0 {
				return ""
			}
			h.Write(buf[:n])
		}
		if err != nil {
			break
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

type dsFile struct{ name, tmp string }

func dsUnzip(zipPath, dir string, notes *[]string) []dsFile {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		*notes = append(*notes, "That zip file could not be opened.")
		return nil
	}
	defer zr.Close()
	var files []dsFile
	var total int64
	for i, f := range zr.File {
		if i >= dsZipMaxEntries {
			break
		}
		name := strings.ReplaceAll(f.Name, `\`, "/")
		base := path.Base(name)
		if strings.HasSuffix(name, "/") || strings.Contains(name, "__MACOSX/") || strings.HasPrefix(base, ".") || !reDsLua.MatchString(base) {
			continue
		}
		if len(files) >= dsPerHour {
			*notes = append(*notes, "Skipped `"+base+"`: too many files in one zip.")
			continue
		}
		if f.Flags&0x1 != 0 {
			*notes = append(*notes, "Skipped `"+base+"`: password protected.")
			continue
		}
		in, err := f.Open()
		if err != nil {
			*notes = append(*notes, "Skipped `"+base+"`: could not be unzipped.")
			continue
		}
		out, err := os.CreateTemp(dir, ".incoming-")
		if err != nil {
			in.Close()
			continue
		}
		limit := min(int64(dsMaxUnzipped), dsMaxUnzippedTotal-total)
		n, _ := io.Copy(out, io.LimitReader(in, limit+1))
		in.Close()
		out.Close()
		if n > limit {
			os.Remove(out.Name())
			*notes = append(*notes, fmt.Sprintf("Skipped `%s`: over %d MB unzipped.", base, dsMaxUnzipped>>20))
			continue
		}
		total += n
		files = append(files, dsFile{base, out.Name()})
	}
	return files
}

func dsKeep(dir, tmp, sum, name string, row map[string]any, kept *[]map[string]any) string {
	dsLock.Lock()
	defer dsLock.Unlock()
	for _, old := range dsIndex(dir) {
		if old["md5"] == sum {
			return "Already have `" + name + "` (MD5 `" + sum + "`)."
		}
	}
	now := time.Now()
	username, _ := row["username"].(string)
	target := dsTargetName(name, username, now)
	for n := 2; ; n++ {
		if _, err := os.Stat(filepath.Join(dir, target)); os.IsNotExist(err) {
			break
		}
		t := dsTargetName(name, username, now)
		target = fmt.Sprintf("%s-%d.lua", t[:len(t)-4], n)
	}
	st, err := os.Stat(tmp)
	if err != nil {
		return "Could not save `" + name + "`. Try again later."
	}
	if err := os.Rename(tmp, filepath.Join(dir, target)); err != nil {
		return "Could not save `" + name + "`. Try again later."
	}
	_ = os.Chmod(filepath.Join(dir, target), 0o640)
	entry := map[string]any{"time": now.Unix(), "file": target, "md5": sum, "bytes": st.Size(), "original": name}
	for k, v := range row {
		entry[k] = v
	}
	line := orderedSubmission(entry)
	if f, err := os.OpenFile(filepath.Join(dir, "submissions.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640); err == nil {
		_, _ = f.Write(append(line, '\n'))
		f.Close()
	}
	*kept = append(*kept, entry)
	return "Received `" + name + "` (" + numberFormat1(float64(st.Size())/1024) + " KB, MD5 `" + sum + "`)."
}

// orderedSubmission is the index line in PHP's key order: time, file, md5, bytes, original, user_id, username, guild_id[, archive].
func orderedSubmission(e map[string]any) []byte {
	o := jobj{}
	for _, k := range []string{"time", "file", "md5", "bytes", "original", "user_id", "username", "guild_id", "archive"} {
		if v, ok := e[k]; ok {
			o = append(o, jkv{k, v})
		}
	}
	b, _ := json.Marshal(o)
	return b
}

func dsEmail(dir string, kept []map[string]any) {
	key := os.Getenv("RESEND_API_KEY")
	to := os.Getenv("DISCORD_SUBMIT_EMAIL_TO")
	if to == "" {
		to = os.Getenv("CONTACT_TO")
	}
	if key == "" || to == "" || len(kept) == 0 {
		return
	}
	from := os.Getenv("CONTACT_FROM")
	if from == "" {
		from = "WoWCensus <onboarding@resend.dev>"
	}
	first := kept[0]
	str := func(m map[string]any, k string) string { s, _ := m[k].(string); return s }
	var lines []string
	for _, r := range kept {
		bytesN, _ := r["bytes"].(int64)
		l := str(r, "file") + "\n  MD5 " + str(r, "md5") + ", " + numberFormat1(float64(bytesN)/1024) + " KB, sent as " + str(r, "original")
		if a := str(r, "archive"); a != "" {
			l += " in " + a
		}
		lines = append(lines, l)
	}
	who := reDsWhoSafe.ReplaceAllString(str(first, "username"), "")
	if who == "" {
		who = "unknown"
	}
	where := " by DM"
	if g := str(first, "guild_id"); g != "" {
		where = " in server " + g
	}
	text := "From Discord user " + who + " (id " + str(first, "user_id") + ")" + where + ":\n\n" + strings.Join(lines, "\n\n") + "\n\nAlso on https://wowcensus.io/upload\n"
	subject := "WoWCensus submit: " + str(first, "original")
	if len(kept) > 1 {
		subject += fmt.Sprintf(" +%d more", len(kept)-1)
	}
	subject += " from " + who
	payload := map[string]any{"from": from, "to": []string{to}, "subject": subject}
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	for _, r := range kept {
		if data, err := os.ReadFile(filepath.Join(dir, str(r, "file"))); err == nil {
			if fw, err := zw.Create(str(r, "file")); err == nil {
				_, _ = fw.Write(data)
			}
		}
	}
	_ = zw.Close()
	if zbuf.Len() <= 28<<20 {
		f := str(first, "file")
		payload["attachments"] = []map[string]string{{"filename": f[:len(f)-4] + ".zip", "content": base64.StdEncoding.EncodeToString(zbuf.Bytes())}}
	} else {
		text += "\n(Too large to attach; download it from /upload.)\n"
	}
	payload["text"] = text
	body, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		log.Printf("discord: Resend: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		log.Printf("discord: Resend returned %d: %s", resp.StatusCode, b)
	}
}

type dsInteraction struct {
	Type          int    `json:"type"`
	ApplicationID string `json:"application_id"`
	Token         string `json:"token"`
	GuildID       string `json:"guild_id"`
	Member        *struct {
		User dsUser `json:"user"`
	} `json:"member"`
	User *dsUser `json:"user"`
	Data struct {
		Name    string `json:"name"`
		Options []struct {
			Name  string `json:"name"`
			Value any    `json:"value"`
		} `json:"options"`
		Resolved struct {
			Attachments map[string]struct {
				Filename string `json:"filename"`
				Size     int64  `json:"size"`
				URL      string `json:"url"`
			} `json:"attachments"`
		} `json:"resolved"`
	} `json:"data"`
}

type dsUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

func dsSubmit(ctx context.Context, in *dsInteraction, kept *[]map[string]any) string {
	var user dsUser
	if in.Member != nil {
		user = in.Member.User
	} else if in.User != nil {
		user = *in.User
	}
	optionID := ""
	for _, o := range in.Data.Options {
		if o.Name == "file" {
			optionID = fmt.Sprint(o.Value)
		}
	}
	att, ok := in.Data.Resolved.Attachments[optionID]
	if !ok {
		return "Attach your save file to /submit."
	}
	isZip := reDsZip.MatchString(att.Filename)
	if !isZip && !reDsLua.MatchString(att.Filename) {
		return `Send a .lua file or a .zip of them. Your save is in WTF\Account\<ACCOUNT>\SavedVariables\WoWCensus.lua.`
	}
	if att.Size > dsMaxBytes {
		return "That file is over 25 MB."
	}
	dir := discordDir()
	if err := os.MkdirAll(dir, 0o770); err != nil {
		log.Printf("discord: cannot create %s", dir)
		return "Storage is unavailable right now. Try again later."
	}
	recent := 0
	for _, r := range dsIndex(dir) {
		t, _ := r["time"].(float64)
		if r["user_id"] == user.ID && int64(t) > time.Now().Unix()-3600 {
			recent++
		}
	}
	allowance := dsPerHour - recent
	if allowance <= 0 {
		return fmt.Sprintf("You have sent %d files in the last hour. Try again later.", dsPerHour)
	}
	body := dsDownload(ctx, att.URL)
	if body == nil {
		return "Could not download the file from Discord. Try again."
	}
	inc, err := os.CreateTemp(dir, ".incoming-")
	if err != nil {
		return "Storage is unavailable right now. Try again later."
	}
	_, _ = inc.Write(body)
	inc.Close()
	incoming := inc.Name()
	var notes []string
	files := []dsFile{{att.Filename, incoming}}
	if isZip {
		files = dsUnzip(incoming, dir, &notes)
		if len(files) == 0 && len(notes) == 0 {
			notes = append(notes, "No .lua files in that zip.")
		}
	}
	row := map[string]any{"user_id": user.ID, "username": user.Username, "guild_id": in.GuildID}
	if isZip {
		row["archive"] = att.Filename
	}
	stored := 0
	defer func() {
		for _, f := range files {
			os.Remove(f.tmp)
		}
		os.Remove(incoming)
	}()
	for _, f := range files {
		sum := dsScan(f.tmp)
		if sum == "" {
			notes = append(notes, "`"+f.name+"` does not look like a WoW Census save (no WoWCensusDB, MarketLensDB or ClassicPlus_Database in it).")
			continue
		}
		if stored >= allowance {
			notes = append(notes, fmt.Sprintf("Skipped `%s`: hourly limit of %d files reached.", f.name, dsPerHour))
			continue
		}
		line := dsKeep(dir, f.tmp, sum, f.name, row, kept)
		if strings.HasPrefix(line, "Received") {
			stored++
		}
		notes = append(notes, line)
	}
	if stored > 0 {
		notes = append(notes, "Thanks for contributing to WoWCensus!")
	}
	msg := strings.Join(notes, "\n")
	if len(msg) > 1900 {
		msg = msg[:1900] + "\n…"
	}
	return msg
}

func (s *Server) discordInteractions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
	w.Header().Set("X-Accel-Expires", "0")
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	pub := os.Getenv("DISCORD_PUBLIC_KEY")
	if !reDsHexKey.MatchString(pub) {
		log.Printf("discord: DISCORD_PUBLIC_KEY is not set")
		w.WriteHeader(http.StatusNotFound)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	sig := r.Header.Get("X-Signature-Ed25519")
	ts := r.Header.Get("X-Signature-Timestamp")
	key, _ := hex.DecodeString(pub)
	sigB, _ := hex.DecodeString(sig)
	if !reDsHexSig.MatchString(sig) || ts == "" || !ed25519.Verify(ed25519.PublicKey(key), append([]byte(ts), raw...), sigB) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("invalid request signature"))
		return
	}
	var in dsInteraction
	if json.Unmarshal(raw, &in) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if in.Type == 1 {
		dsJSON(w, map[string]int{"type": 1})
		return
	}
	if in.Type != 2 || in.Data.Name != "submit" {
		dsJSON(w, map[string]any{"type": 4, "data": map[string]any{"content": "Unknown command.", "flags": 64}})
		return
	}
	dsJSON(w, map[string]any{"type": 5, "data": map[string]any{"flags": 64}})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		var kept []map[string]any
		msg := func() (m string) {
			defer func() {
				if rec := recover(); rec != nil {
					log.Printf("discord: %v", rec)
					m = "Something went wrong storing your file. Try again later."
				}
			}()
			return dsSubmit(ctx, &in, &kept)
		}()
		dsReply(in.ApplicationID, in.Token, msg)
		dsEmail(discordDir(), kept)
	}()
}
