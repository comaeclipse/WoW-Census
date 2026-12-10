package web

import (
	"bufio"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"wowcensus.io/go-site/internal/store"
)

// /upload: the private Lua file exchange (src/upload.php). It exists only when a password hash is set:
// UPLOAD_PASSWORD_HASH(_FILE), else ADMIN_PASSWORD_HASH(_FILE). PHP's password_hash() output ($2y$ bcrypt)
// is accepted as is.

const (
	uploadMaxBytes = 25 << 20
	uploadIdle     = 43200
)

func envOrFile(name string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	if f := os.Getenv(name + "_FILE"); f != "" {
		if b, err := os.ReadFile(f); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

func passwordHash(names ...string) string {
	for _, n := range names {
		if h := envOrFile(n); strings.HasPrefix(h, "$2") {
			return h
		}
	}
	return ""
}

func checkPassword(hash, pw string) bool {
	if strings.HasPrefix(hash, "$2y$") {
		hash = "$2a$" + hash[4:]
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

// loginLimiter is admin_failures(): failed logins per visitor address, 8 per 15 minutes.
type loginLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

var logins = &loginLimiter{hits: map[string][]time.Time{}}

func (l *loginLimiter) blocked(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	var keep []time.Time
	for _, t := range l.hits[ip] {
		if time.Since(t) < 15*time.Minute {
			keep = append(keep, t)
		}
	}
	l.hits[ip] = keep
	return len(keep) >= 8
}

func (l *loginLimiter) fail(ip string) {
	l.mu.Lock()
	l.hits[ip] = append(l.hits[ip], time.Now())
	l.mu.Unlock()
}
func (l *loginLimiter) clear(ip string) { l.mu.Lock(); delete(l.hits, ip); l.mu.Unlock() }

var reUploadName = regexp.MustCompile(`(?i)\A[A-Za-z0-9][A-Za-z0-9._ -]*\.lua\z`)

func uploadName(n string) bool {
	return len(n) <= 180 && reUploadName.MatchString(n) && !strings.Contains(n, "..")
}

func uploadDir() string {
	if d := os.Getenv("LUA_UPLOAD_DIR"); d != "" {
		return d
	}
	return "/srv/wowcensus/lua-uploads"
}

func discordDir() string {
	if d := os.Getenv("DISCORD_SUBMIT_DIR"); d != "" {
		return strings.TrimRight(d, `/\`)
	}
	return "/srv/wowcensus/discord-submissions"
}

func upH(s string) string { return blogEsc(s) }

func upPage(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	io.WriteString(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>Lua files · WoWCensus</title><style>`+
		`:root{color-scheme:dark;font:16px system-ui,sans-serif;background:#101720;color:#edf3fa}*{box-sizing:border-box}body{max-width:820px;margin:40px auto;padding:0 18px}h1{margin:0 0 8px}p{color:#b9c8d6}a{color:#91c9ff}form{margin:0}input,button{font:inherit}input[type=password]{padding:10px;background:#192632;color:white;border:1px solid #52677a;border-radius:7px;width:100%;max-width:340px}button,.button{background:#456e96;color:white;border:0;border-radius:7px;padding:9px 15px;cursor:pointer}button:hover,.button:hover{background:#5d87ad}.top{display:flex;justify-content:space-between;gap:16px;align-items:center}.drop{display:block;margin:28px 0;padding:46px 20px;text-align:center;border:2px dashed #6685a1;border-radius:14px;background:#192632;cursor:pointer}.drop.drag{background:#24435c;border-color:#a7d6ff}.drop input{position:absolute;width:1px;height:1px;opacity:0}.drop strong{display:block;font-size:1.2rem}.drop small{display:block;margin-top:7px;color:#b9c8d6}.list{list-style:none;padding:0;margin:18px 0}.list li{display:flex;align-items:center;gap:14px;padding:13px 0;border-bottom:1px solid #344759}.file{flex:1;min-width:0;overflow-wrap:anywhere}.meta{display:block;color:#aabac9;font-size:.8rem;margin-top:4px}.delete{background:#7f3640;min-width:38px}.delete:hover{background:#aa4753}.notice{padding:11px 14px;border-radius:8px;background:#264830;color:#d7f5da}.error{background:#5a2730;color:#ffe2e4}.progress{min-height:24px}</style></head><body>`+
		body+`</body></html>`)
}

type upFile struct {
	Name, MD5 string
	Size      int64
	Time      time.Time
}

func uploadFiles(dir string) []upFile {
	ents, _ := os.ReadDir(dir)
	var out []upFile
	for _, e := range ents {
		if !e.Type().IsRegular() || !uploadName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, upFile{Name: e.Name(), Size: info.Size(), Time: info.ModTime(), MD5: fileMD5(filepath.Join(dir, e.Name()))})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Time.Equal(out[j].Time) {
			return out[i].Time.After(out[j].Time)
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func fileMD5(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := md5.New()
	io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))
}

func regularFile(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode().IsRegular()
}

type discordRow struct {
	File, Original, Archive, MD5, Username string
	Bytes, Time                            int64
}

func discordFiles(dir string) []discordRow {
	f, err := os.Open(filepath.Join(dir, "submissions.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []discordRow
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var raw map[string]any
		if json.Unmarshal(sc.Bytes(), &raw) != nil {
			continue
		}
		str := func(k string) string { v, _ := raw[k].(string); return v }
		num := func(k string) int64 { v, _ := raw[k].(float64); return int64(v) }
		row := discordRow{File: str("file"), Original: str("original"), Archive: str("archive"), MD5: str("md5"), Username: str("username"), Bytes: num("bytes"), Time: num("time")}
		if _, ok := raw["archive"]; !ok {
			row.Archive = ""
		}
		if uploadName(row.File) && regularFile(filepath.Join(dir, row.File)) {
			out = append(out, row)
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func kb(n int64) string { return numberFormat1(float64(n) / 1024) }

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	hash := passwordHash("UPLOAD_PASSWORD_HASH", "ADMIN_PASSWORD_HASH")
	if hash == "" {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if r.URL.Path == "/upload/" {
		http.Redirect(w, r, "/upload", http.StatusMovedPermanently)
		return
	}
	sess := s.session(w, r, "upload", "/upload")
	ctx := r.Context()
	authed := sess.Answer == "auth" && time.Now().Unix()-sess.Issued < uploadIdle
	if sess.CSRF == "" {
		sess.CSRF = randHex(24)
		s.saveSession(ctx, sess)
	}
	errMsg, status := "", http.StatusOK
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
		_ = r.ParseMultipartForm(32 << 20)
	}
	csrfOK := sameString(sess.CSRF, r.PostFormValue("csrf"))
	switch {
	case r.Method == http.MethodPost && !csrfOK:
		status, errMsg = http.StatusForbidden, "Session expired. Reload and try again."
	case r.Method == http.MethodPost && r.PostFormValue("action") == "login" && !authed:
		ip := visitorIP(r)
		if logins.blocked(ip) {
			status, errMsg = http.StatusTooManyRequests, "Too many attempts. Try again later."
		} else if checkPassword(hash, r.PostFormValue("password")) {
			logins.clear(ip)
			old := sess.id
			sess.id = randHex(24)
			sess.Answer, sess.Issued, sess.CSRF = "auth", time.Now().Unix(), randHex(24)
			s.saveSession(ctx, sess)
			_ = s.store.SaveSession(ctx, old, "upload", store.FormSession{})
			http.SetCookie(w, &http.Cookie{Name: "wcs_upload", Value: sess.id, Path: "/upload", HttpOnly: true, Secure: r.Header.Get("CF-Visitor") != "" || r.TLS != nil, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/upload", http.StatusSeeOther)
			return
		} else {
			logins.fail(ip)
			status, errMsg = http.StatusUnauthorized, "Wrong password."
		}
	}
	if !authed {
		body := `<h1>Lua file exchange</h1><p>Sign in to upload or retrieve your files.</p>`
		if errMsg != "" {
			body += `<p class="notice error">` + upH(errMsg) + `</p>`
		}
		body += `<form method="post" action="/upload"><input type="hidden" name="action" value="login"><input type="hidden" name="csrf" value="` + sess.CSRF + `"><p><label for="password">Password</label></p><input id="password" type="password" name="password" autocomplete="current-password" required><p><button>Sign in</button></p></form>`
		upPage(w, status, body)
		return
	}
	sess.Issued = time.Now().Unix()
	s.saveSession(ctx, sess)
	dir := uploadDir()
	if r.Method == http.MethodPost && errMsg == "" {
		switch action := r.PostFormValue("action"); action {
		case "logout":
			sess.Answer, sess.CSRF = "", ""
			s.saveSession(ctx, sess)
			http.Redirect(w, r, "/upload", http.StatusSeeOther)
			return
		case "delete", "delete-discord":
			name := r.PostFormValue("name")
			from := dir
			if action == "delete-discord" {
				from = discordDir()
			}
			p := filepath.Join(from, name)
			if !uploadName(name) || !regularFile(p) {
				status, errMsg = http.StatusNotFound, "File not found."
			} else if os.Remove(p) != nil {
				status, errMsg = http.StatusInternalServerError, "Could not delete the file."
			} else {
				http.Redirect(w, r, "/upload?deleted=1", http.StatusSeeOther)
				return
			}
		case "upload":
			var files []*multipartFile
			if r.MultipartForm != nil {
				for _, fh := range r.MultipartForm.File["files[]"] {
					fh := fh
					files = append(files, &multipartFile{fh.Filename, fh.Size, func() (multipartFileReader, error) { return fh.Open() }})
				}
			}
			if len(files) == 0 {
				errMsg = "Choose one or more .lua files."
				break
			}
			if os.MkdirAll(dir, 0o700) != nil {
				errMsg = "Storage is unavailable."
				break
			}
			for _, f := range files {
				if !uploadName(f.name) || f.size < 1 || f.size > uploadMaxBytes {
					errMsg = "Only nonempty .lua files up to 25 MB are accepted."
					break
				}
				target := filepath.Join(dir, f.name)
				if _, err := os.Lstat(target); err == nil {
					stem := strings.TrimSuffix(f.name, f.name[len(f.name)-4:])
					if len(stem) > 150 {
						stem = stem[:150]
					}
					suffix := time.Now().UTC().Format("20060102-150405")
					for n := 1; ; n++ {
						cand := stem + "-" + suffix
						if n > 1 {
							cand += "-" + strconv.Itoa(n)
						}
						target = filepath.Join(dir, cand+".lua")
						if _, err := os.Lstat(target); err != nil {
							break
						}
					}
				}
				if err := f.saveTo(target); err != nil {
					errMsg = "Could not save " + f.name + "."
					break
				}
			}
			if errMsg == "" {
				http.Redirect(w, r, "/upload?uploaded=1", http.StatusSeeOther)
				return
			}
		}
	}
	q := r.URL.Query()
	if r.Method == http.MethodGet && (q.Has("download") || q.Has("discord")) {
		name, from := q.Get("download"), dir
		if !q.Has("download") {
			name, from = q.Get("discord"), discordDir()
		}
		p := filepath.Join(from, name)
		if !uploadName(name) || !regularFile(p) {
			http.Error(w, "File not found", http.StatusNotFound)
			return
		}
		st, _ := os.Stat(p)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
		f, _ := os.Open(p)
		defer f.Close()
		io.Copy(w, f)
		return
	}
	csrf := sess.CSRF
	var b strings.Builder
	b.WriteString(`<div class="top"><div><h1>Lua file exchange</h1><p>Move SavedVariables between your computers. Files stay here until you delete them.</p></div><form method="post"><input type="hidden" name="action" value="logout"><input type="hidden" name="csrf" value="` + csrf + `"><button>Sign out</button></form></div>`)
	switch {
	case errMsg != "":
		b.WriteString(`<p class="notice error" role="alert">` + upH(errMsg) + `</p>`)
	case q.Has("uploaded"):
		b.WriteString(`<p class="notice">Upload complete.</p>`)
	case q.Has("deleted"):
		b.WriteString(`<p class="notice">File deleted.</p>`)
	}
	b.WriteString(`<form id="upload-form" method="post" enctype="multipart/form-data" action="/upload"><input type="hidden" name="action" value="upload"><input type="hidden" name="csrf" value="` + csrf + `"><label class="drop" id="drop"><strong>Drop .lua files here or click to choose</strong><small>Up to 25 MB per file</small><input id="files" type="file" name="files[]" accept=".lua" multiple required></label><button type="submit">Upload files</button><p class="progress" id="progress" role="status"></p></form><h2>Files</h2><ul class="list">`)
	files := uploadFiles(dir)
	if len(files) == 0 {
		b.WriteString(`<li>No files uploaded yet.</li>`)
	}
	del := func(action, name string) string {
		return `<form method="post" action="/upload" onsubmit="return confirm('Delete this file?')"><input type="hidden" name="action" value="` + action + `"><input type="hidden" name="csrf" value="` + csrf + `"><input type="hidden" name="name" value="` + name + `"><button class="delete" aria-label="Delete ` + name + `" title="Delete">X</button></form></li>`
	}
	for _, f := range files {
		n := upH(f.Name)
		b.WriteString(`<li><div class="file"><a href="/upload?download=` + strings.ReplaceAll(url.QueryEscape(f.Name), "+", "%20") + `">` + n + `</a><span class="meta">` + kb(f.Size) + ` KB · MD5 ` + f.MD5 + ` · ` + f.Time.UTC().Format("2006-01-02 15:04") + ` UTC</span></div>` + del("delete", n))
	}
	b.WriteString(`</ul><h2>Discord submissions</h2><p>Sent by players with <code>/submit</code>. Unverified: check before importing.</p><ul class="list">`)
	rows := discordFiles(discordDir())
	if len(rows) == 0 {
		b.WriteString(`<li>No submissions yet.</li>`)
	}
	for _, row := range rows {
		n := upH(row.File)
		sent := upH(row.Original)
		if row.Archive != "" {
			sent += " in " + upH(row.Archive)
		}
		user := row.Username
		if user == "" {
			user = "?"
		}
		b.WriteString(`<li><div class="file"><a href="/upload?discord=` + strings.ReplaceAll(url.QueryEscape(row.File), "+", "%20") + `">` + n + `</a><span class="meta">` +
			kb(row.Bytes) + ` KB · MD5 ` + upH(row.MD5) + ` · ` + time.Unix(row.Time, 0).UTC().Format("2006-01-02 15:04") + ` UTC · from ` + upH(user) + ` · sent as ` + sent + `</span></div>` + del("delete-discord", n))
	}
	b.WriteString(`</ul><script>const drop=document.getElementById("drop"),input=document.getElementById("files"),status=document.getElementById("progress");for(const event of ["dragenter","dragover"]){drop.addEventListener(event,e=>{e.preventDefault();drop.classList.add("drag")})}for(const event of ["dragleave","drop"]){drop.addEventListener(event,e=>{e.preventDefault();drop.classList.remove("drag")})}drop.addEventListener("drop",e=>{input.files=e.dataTransfer.files;status.textContent=input.files.length+" file(s) selected"});input.addEventListener("change",()=>status.textContent=input.files.length+" file(s) selected");document.getElementById("upload-form").addEventListener("submit",()=>status.textContent="Uploading…");</script>`)
	upPage(w, status, b.String())
}

type multipartFile struct {
	name string
	size int64
	open func() (multipartFileReader, error)
}

type multipartFileReader = interface {
	io.Reader
	io.Closer
}

func (f *multipartFile) saveTo(target string) error {
	src, err := f.open()
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		os.Remove(target)
		return err
	}
	return dst.Close()
}
