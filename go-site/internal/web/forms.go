package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"log"
	"net"
	"net/http"
	"net/mail"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"wowcensus.io/go-site/internal/store"
)

// The site's forms: the shoutbox (src/shoutbox.php), blog comments (src/blog-comments.php) and the
// contact form (src/contact.php). Each keeps a per-visitor session under its own cookie path, like PHP's
// session_start(['cookie_path' => ...]); the session rows live in PostgreSQL.

// ---------------------------------------------------------------- visitor identity

var cloudflareRanges = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{
		"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22",
		"141.101.64.0/18", "108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20",
		"197.234.240.0/22", "198.41.128.0/17", "162.158.0.0/15", "104.16.0.0/13",
		"104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
		"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32",
		"2405:8100::/32", "2a06:98c0::/29", "2c0f:f248::/32",
	} {
		_, n, _ := net.ParseCIDR(c)
		out = append(out, n)
	}
	return out
}()

// peerIP is the TCP peer as nginx saw it: X-Real-IP when the request came through the local proxy.
func peerIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); net.ParseIP(real) != nil {
			return real
		}
	}
	return host
}

// visitorIP is src/visitor-ip.php: Cloudflare's visitor header, trusted only when the peer is Cloudflare.
func visitorIP(r *http.Request) string {
	peer := peerIP(r)
	cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))
	if net.ParseIP(cf) != nil {
		if p := net.ParseIP(peer); p != nil {
			for _, n := range cloudflareRanges {
				if n.Contains(p) {
					return cf
				}
			}
		}
	}
	return peer
}

// posterKey is the HMAC key for visitor hashes. It must equal production's SHOUTBOX_HASH_KEY so votes,
// bans and timeouts carried over from the PHP site still match their visitors.
func posterKey() []byte {
	for _, k := range []string{"WC_SHOUTBOX_HASH_KEY", "SHOUTBOX_HASH_KEY", "WC_VOTER_KEY"} {
		if v := os.Getenv(k); v != "" {
			return []byte(v)
		}
	}
	return []byte("wowcensus-demo")
}

// voterHash keys a vote, shout or comment to the visitor without keeping the raw address.
func voterHash(r *http.Request) string {
	m := hmac.New(sha256.New, posterKey())
	m.Write([]byte(visitorIP(r)))
	return hex.EncodeToString(m.Sum(nil))
}

// ---------------------------------------------------------------- sessions

type formSession struct {
	id, scope string
	store.FormSession
}

func (s *Server) session(w http.ResponseWriter, r *http.Request, scope, path string) *formSession {
	name := "wcs_" + scope
	id := ""
	if c, err := r.Cookie(name); err == nil && len(c.Value) == 48 {
		id = c.Value
	}
	fs := &formSession{id: id, scope: scope}
	if id != "" {
		if f, err := s.store.GetSession(r.Context(), id, scope); err == nil {
			fs.FormSession = f
		}
	}
	if fs.id == "" {
		fs.id = randHex(24)
	}
	secure := r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" || r.Header.Get("CF-Visitor") != ""
	http.SetCookie(w, &http.Cookie{Name: name, Value: fs.id, Path: path, HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
	return fs
}

func (s *Server) saveSession(ctx context.Context, fs *formSession) {
	if err := s.store.SaveSession(ctx, fs.id, fs.scope, fs.FormSession); err != nil {
		log.Printf("session %s: %v", fs.scope, err)
	}
}

func sameString(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// ---------------------------------------------------------------- slur filter (src/shoutbox-filter.php)

var shoutFilterTerms = []string{
	"nigger", "nigga", "niggah", "nigguh", "nig", "niglet", "nignog", "sandnigger",
	"chink", "gook", "spic", "spick", "wetback", "beaner", "kike", "kyke", "heeb",
	"coon", "jigaboo", "jiggaboo", "porch monkey", "darkie", "darky", "golliwog",
	"raghead", "towelhead", "zipperhead", "paki", "wop", "dago", "ching chong", "chingchong",
	"faggot", "fagot", "fag", "faggy", "dyke", "tranny", "trannie", "shemale",
	"retard", "retarded", "mongoloid",
	"kkk", "heil hitler", "sieg heil", "white power", "gas the jews", "1488",
}

var shoutFilterLeet = map[byte]string{
	'a': "a@4^", 'b': "b8", 'c': "ck(", 'e': "e3", 'g': "g69", 'i': "i1!|l",
	'l': "l1|", 'o': "o0", 's': "s$5z", 't': "t7+", 'z': "z2s",
}

func filterClass(c byte) string {
	chars := shoutFilterLeet[c]
	if chars == "" {
		chars = string(c)
	}
	var b strings.Builder
	b.WriteByte('[')
	for _, r := range chars {
		if strings.ContainsRune(`\^]-[`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte(']')
	return b.String()
}

// shoutFilters are the PHP patterns without their look-arounds (RE2 has none): each is anchored at a
// candidate start and ends by consuming the following non-word character or the end of the text.
var shoutFilters = func() []*regexp.Regexp {
	var compact, spaced []string
	const gap = `[^\p{L}\p{N}\s]{0,2}`
	for _, term := range shoutFilterTerms {
		var words []string
		for _, word := range strings.Split(term, " ") {
			var runs []string
			for i := 0; i < len(word); {
				j := i
				for j < len(word) && word[j] == word[i] {
					j++
				}
				class := filterClass(word[i])
				runs = append(runs, class+"(?:"+gap+class+"){"+strconv.Itoa(j-i-1)+",}")
				i = j
			}
			words = append(words, strings.Join(runs, gap))
		}
		compact = append(compact, strings.Join(words, `[^\p{L}\p{N}]+`))
		if !strings.Contains(term, " ") {
			var cls []string
			for i := 0; i < len(term); i++ {
				cls = append(cls, filterClass(term[i]))
			}
			spaced = append(spaced, strings.Join(cls, `[^\p{L}\p{N}]*\s[^\p{L}\p{N}]*`))
		}
	}
	wrap := func(alts []string) *regexp.Regexp {
		return regexp.MustCompile(`(?i)^((?:` + strings.Join(alts, "|") + `)(?:e?[sz])?)(?:[^\p{L}\p{N}]|$)`)
	}
	return []*regexp.Regexp{wrap(compact), wrap(spaced)}
}()

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

// shoutCensor returns text with each slur replaced by asterisks, and whether anything matched.
func shoutCensor(text string) (string, bool) {
	hit := false
	for _, re := range shoutFilters {
		var out strings.Builder
		prev := rune(0)
		for i := 0; i < len(text); {
			if !isWordRune(prev) {
				if m := re.FindStringSubmatchIndex(text[i:]); m != nil {
					core := text[i : i+m[3]]
					out.WriteString(strings.Repeat("*", utf8.RuneCountInString(core)))
					hit = true
					i += m[3]
					prev, _ = utf8.DecodeLastRuneInString(core)
					continue
				}
			}
			r, n := utf8.DecodeRuneInString(text[i:])
			out.WriteString(text[i : i+n])
			prev = r
			i += n
		}
		text = out.String()
	}
	return text, hit
}

// ---------------------------------------------------------------- shoutbox

const (
	shoutCooldown = 60
	shoutStrikes  = 3
)

func shoutTimeoutMinutes(previous int) int { return []int{1, 3, 5, 10, 15}[min(previous, 4)] }

func shoutDuration(seconds int64) string {
	minutes := max(1, (seconds+59)/60)
	if minutes < 120 {
		if minutes == 1 {
			return "1 minute"
		}
		return strconv.FormatInt(minutes, 10) + " minutes"
	}
	hours := (minutes + 59) / 60
	if hours < 48 {
		return strconv.FormatInt(hours, 10) + " hours"
	}
	return strconv.FormatInt((hours+23)/24, 10) + " days"
}

// badRunes reports a control character (or DEL) in s other than those in allowed.
func badRunes(s, allowed string) bool {
	for _, r := range s {
		if (r < 0x20 || r == 0x7f) && !strings.ContainsRune(allowed, r) {
			return true
		}
	}
	return false
}

func (s *Server) shoutbox(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	sess := s.session(w, r, "shoutbox", "/shoutbox")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	ctx := r.Context()
	name, message, errMsg := "", "", ""
	fresh := r.Method == http.MethodPost
	_, posted := r.URL.Query()["posted"]
	status := http.StatusOK
	if fresh && r.PostFormValue("init") != "1" {
		name, message = strings.TrimSpace(r.PostFormValue("name")), strings.TrimSpace(r.PostFormValue("message"))
		answer, issued := sess.Answer, sess.Issued
		sess.Answer, sess.Issued = "", 0
		now := time.Now().Unix()
		switch {
		case sess.CSRF == "" || !sameString(sess.CSRF, r.PostFormValue("csrf")):
			errMsg = "The form expired. Please reload and try again."
		case r.PostFormValue("website") != "":
			errMsg = "Could not post that shout."
		case answer == "" || now-issued > 3600 || now-issued < 2:
			errMsg = "The human check expired. Please try the new question."
		case !sameString(answer, strings.TrimSpace(r.PostFormValue("captcha"))):
			errMsg = "The math answer was incorrect. Try the new question."
		case name == "" || utf8.RuneCountInString(name) > 32 || badRunes(name, ""):
			errMsg = "Use a name of 1–32 characters."
		case message == "" || utf8.RuneCountInString(message) > 280 || badRunes(message, "\t\n"):
			errMsg = "Use a message of 1–280 characters."
		default:
			cn, h1 := shoutCensor(name)
			cm, h2 := shoutCensor(message)
			msg, err := s.store.PostShout(ctx, voterHash(r), cn, cm, h1 || h2, now,
				store.ShoutRules{Cooldown: shoutCooldown, Strikes: shoutStrikes, Timeout: shoutTimeoutMinutes}, shoutDuration)
			if err != nil {
				log.Printf("shoutbox: %v", err)
				status, errMsg = http.StatusServiceUnavailable, "The shoutbox is temporarily unavailable. Please try again later."
			} else if msg != "" {
				errMsg = msg
			} else {
				sess.CSRF = ""
				s.saveSession(ctx, sess)
				http.Redirect(w, r, "/shoutbox/?posted="+randHex(4), http.StatusSeeOther)
				return
			}
		}
	}
	entries, err := s.store.Shouts(ctx)
	if err != nil {
		log.Printf("shoutbox: %v", err)
		status, errMsg, entries = http.StatusServiceUnavailable, "The shoutbox is temporarily unavailable. Please try again later.", nil
	}
	if errMsg != "" && status == http.StatusOK {
		status = http.StatusBadRequest
	}
	question := ""
	if fresh {
		sess.CSRF = randHex(24)
		a, b := randInt(2, 9), randInt(2, 9)
		sess.Answer, sess.Issued = strconv.FormatInt(a+b, 10), time.Now().Unix()
		question = "Human check: " + strconv.FormatInt(a, 10) + " + " + strconv.FormatInt(b, 10) + " = ?"
	}
	s.saveSession(ctx, sess)
	body := shoutboxHTML(entries, name, message, question, errMsg, posted, fresh, sess.CSRF)
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	s.render(w, r, view{tmpl: "framed", title: "Shoutbox – WoWCensus", pageKey: "shoutbox", seo: seoNone, robots: "noindex,follow",
		route: map[string]any{"page": "shoutbox"}, body: framedBody{HTML: body, PageKey: "shoutbox"}})
}

func shoutboxHTML(entries []store.Shout, name, message, question, errMsg string, posted, fresh bool, csrf string) string {
	var b strings.Builder
	b.WriteString("<main class=\"main shoutbox\">\n  " + string(crumbHTML(nil, "Shoutbox", "")) + "\n  <table class=\"forumline sb\" cellspacing=\"1\">\n    <tr><th>Shoutbox</th></tr>\n    <tr><td class=\"row1 sb-log-cell\">\n      <div id=\"shoutbox-recent\" class=\"sb-log\" tabindex=\"0\" aria-label=\"Recent shouts, newest last\">\n")
	if len(entries) == 0 {
		b.WriteString("        <p class=\"sb-empty\">No shouts yet. Be the first!</p>\n")
	}
	for _, e := range entries {
		n, _ := shoutCensor(e.Name)
		m, _ := shoutCensor(e.Message)
		at := time.Unix(e.CreatedAt, 0).UTC()
		b.WriteString(`        <div class="sb-line" data-id="` + strconv.FormatInt(e.ID, 10) + `"><time class="sb-time" datetime="` + at.Format("2006-01-02T15:04:05+00:00") +
			`" title="` + at.Format("Mon Jan 2, 2006 3:04 pm") + ` UTC">[` + at.Format("02 Jan 15:04") + `]</time> <b class="sb-name sb-c` +
			strconv.FormatUint(uint64(crc32.ChecksumIEEE([]byte(strings.ToLower(n)))%8), 10) + `">` + blogEsc(n) + `</b>: <span class="sb-msg">` + blogEsc(m) + "</span></div>\n")
	}
	b.WriteString("      </div>\n    </td></tr>\n    <tr><td class=\"row2 sb-post-cell\">\n      <div id=\"shoutbox-status\">\n")
	if posted {
		b.WriteString("        <p class=\"shoutbox-ok\" role=\"status\">Your shout was posted!</p>\n")
	}
	if errMsg != "" {
		b.WriteString("        <p class=\"shoutbox-error\" role=\"alert\">" + blogEsc(errMsg) + "</p>\n")
	}
	b.WriteString("      </div>\n      <div id=\"shoutbox-post\">\n")
	if !fresh {
		b.WriteString("        <form method=\"post\" action=\"/shoutbox/\" class=\"sb-form\">\n          <input type=\"hidden\" name=\"init\" value=\"1\">\n          <button type=\"submit\" class=\"mainoption\">Open shout form &raquo;</button>\n        </form>\n")
	} else {
		b.WriteString(`        <form id="shoutbox-form" method="post" action="/shoutbox/" class="sb-form">
          <input type="hidden" name="csrf" value="` + blogEsc(csrf) + `">
          <p class="shoutbox-trap" aria-hidden="true"><label>Website <input name="website" tabindex="-1" autocomplete="off"></label></p>
          <label class="sb-name-field">Name: <input class="post" name="name" maxlength="32" required value="` + blogEsc(name) + `" autocomplete="nickname"></label>
          <label class="sb-msg-field">Shout: <input class="post" name="message" maxlength="280" required value="` + blogEsc(message) + `" autocomplete="off"></label>
          <label class="sb-check-field">` + blogEsc(question) + ` <input class="post" name="captcha" inputmode="numeric" pattern="[0-9]+" maxlength="3" size="3" required autocomplete="off"></label>
          <button type="submit" class="mainoption">Shout!</button>
          <span class="sb-count" aria-live="polite"><span id="shoutbox-count">280</span> chars left</span>
        </form>
`)
	}
	b.WriteString("      </div>\n    </td></tr>\n    <tr><td class=\"catBottom\">\n      <a href=\"/shoutbox/\" id=\"shoutbox-refresh\">Refresh</a> &middot;\n      <span id=\"shoutbox-auto\">Auto-refresh every 30 seconds</span> &middot;\n      <label class=\"sb-sound\" hidden><input type=\"checkbox\" id=\"shoutbox-sound\"> Enable sounds</label> &middot;\n      Plain text only, one shout every 60 seconds. Keep it friendly!\n    </td></tr>\n  </table>\n  <script>\n" +
		strings.ReplaceAll(shoutboxScript, "@@ding@@", blogEsc(asset("shoutbox-new.mp3"))) + "  </script>\n</main>")
	return b.String()
}

const shoutboxScript = `  (function () {
    var url = '/shoutbox/', busy = false;
    var ding = new Audio('@@ding@@'), sound = document.getElementById('shoutbox-sound');
    try { sound.checked = localStorage.getItem('shoutbox-sound') === '1'; } catch (e) {}
    sound.parentNode.hidden = false;
    sound.addEventListener('change', function () {
      try { localStorage.setItem('shoutbox-sound', sound.checked ? '1' : '0'); } catch (e) {}
      if (sound.checked) { ding.currentTime = 0; ding.play().catch(function () {}); }
    });
    function newestId() {
      var lines = document.querySelectorAll('#shoutbox-recent .sb-line');
      return lines.length ? +lines[lines.length - 1].getAttribute('data-id') : 0;
    }
    function swapLog(doc, stick) {
      var log = document.getElementById('shoutbox-recent'), top = log.scrollTop;
      var atBottom = stick || log.scrollHeight - top - log.clientHeight < 20;
      swap(doc, ['shoutbox-recent']);
      log = document.getElementById('shoutbox-recent');
      log.scrollTop = atBottom ? log.scrollHeight : top;
    }
    function request(body) {
      var opts = body === undefined ? {credentials: 'same-origin', cache: 'no-store'}
        : {method: 'POST', credentials: 'same-origin', headers: {'Content-Type': 'application/x-www-form-urlencoded'}, body: body};
      return fetch(url, opts).then(function (r) {
        return r.text().then(function (html) { return {r: r, doc: new DOMParser().parseFromString(html, 'text/html')}; });
      });
    }
    function swap(doc, ids) {
      ids.forEach(function (id) {
        var next = doc.getElementById(id), old = document.getElementById(id);
        if (next && old) old.replaceWith(next);
      });
    }
    function savedName() { try { return localStorage.getItem('shoutbox-name') || ''; } catch (e) { return ''; } }
    function count() {
      var msg = document.querySelector('#shoutbox-form [name=message]'), out = document.getElementById('shoutbox-count');
      if (msg && out) out.textContent = 280 - msg.value.length;
    }
    function status(kind, text) {
      var box = document.getElementById('shoutbox-status');
      box.innerHTML = '';
      if (!text) return;
      var p = document.createElement('p');
      p.className = 'shoutbox-' + kind;
      p.setAttribute('role', kind === 'ok' ? 'status' : 'alert');
      p.textContent = text;
      box.appendChild(p);
    }
    function openForm(name) {
      return request('init=1').then(function (res) {
        swap(res.doc, ['shoutbox-post']);
        swapLog(res.doc);
        var field = document.querySelector('#shoutbox-form [name=name]');
        if (field && !field.value) field.value = name || savedName();
        count();
      });
    }
    function refresh() {
      if (busy) return;
      var seen = newestId();
      request().then(function (res) {
        swapLog(res.doc);
        if (sound.checked && newestId() > seen) { ding.currentTime = 0; ding.play().catch(function () {}); }
      }).catch(function () {});
    }
    document.addEventListener('submit', function (ev) {
      var form = ev.target;
      if (form.id !== 'shoutbox-form') return;
      ev.preventDefault();
      if (busy) return;
      busy = true;
      var name = form.elements.name.value;
      try { localStorage.setItem('shoutbox-name', name); } catch (e) {}
      form.querySelector('button').disabled = true;
      request(new URLSearchParams(new FormData(form)).toString()).then(function (res) {
        swapLog(res.doc, true);
        if (res.r.redirected) {
          return openForm(name).then(function () {
            status('ok', 'Your shout was posted!');
            var msg = document.querySelector('#shoutbox-form [name=message]');
            if (msg) msg.focus();
          });
        }
        swap(res.doc, ['shoutbox-post', 'shoutbox-status']);
        count();
      }).catch(function () {
        status('error', 'Could not reach the shoutbox. Please try again.');
        form.querySelector('button').disabled = false;
      }).then(function () { busy = false; });
    });
    document.addEventListener('input', function (ev) { if (ev.target.name === 'message') count(); });
    document.getElementById('shoutbox-refresh').addEventListener('click', function (ev) { ev.preventDefault(); refresh(); });
    setInterval(function () { if (!document.hidden) refresh(); }, 30000);
    var log = document.getElementById('shoutbox-recent');
    log.scrollTop = log.scrollHeight;
    openForm().catch(function () {});
  })();
`

// ---------------------------------------------------------------- blog captcha image

const blogCaptchaChars = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

func newCaptchaCode() string {
	var b strings.Builder
	for i := 0; i < 5; i++ {
		b.WriteByte(blogCaptchaChars[randInt(0, int64(len(blogCaptchaChars)-1))])
	}
	return b.String()
}

func rgb(r, g, b int64) color.RGBA { return color.RGBA{uint8(r), uint8(g), uint8(b), 255} }

// captchaPNG draws code small with a bitmap font and scales it up 2x, like blog_captcha_image().
func captchaPNG(code string) []byte {
	const w, h = 90, 26
	small := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(small, small.Bounds(), image.NewUniform(rgb(235, 226, 204)), image.Point{}, draw.Src)
	line := func(x0, y0, x1, y1 int, c color.Color) {
		dx, dy := x1-x0, y1-y0
		steps := max(abs(dx), abs(dy), 1)
		for i := 0; i <= steps; i++ {
			small.Set(x0+dx*i/steps, y0+dy*i/steps, c)
		}
	}
	for i := 0; i < 6; i++ {
		line(int(randInt(0, w)), int(randInt(0, h)), int(randInt(0, w)), int(randInt(0, h)), rgb(randInt(120, 200), randInt(110, 180), randInt(80, 150)))
	}
	for i, ch := range code {
		d := font.Drawer{Dst: small, Src: image.NewUniform(rgb(randInt(20, 90), randInt(10, 60), randInt(0, 40))), Face: basicfont.Face7x13,
			Dot: fixed.P(8+i*16+int(randInt(-2, 2)), int(randInt(2, 9))+11)}
		d.DrawString(string(ch))
	}
	for i := 0; i < 80; i++ {
		small.Set(int(randInt(0, w-1)), int(randInt(0, h-1)), rgb(randInt(60, 160), randInt(50, 140), randInt(30, 110)))
	}
	big := image.NewRGBA(image.Rect(0, 0, w*2, h*2))
	draw.BiLinear.Scale(big, big.Bounds(), small, small.Bounds(), draw.Src, nil)
	var buf bytes.Buffer
	_ = png.Encode(&buf, big)
	return buf.Bytes()
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// ---------------------------------------------------------------- contact (Resend)

func contactSend(ctx context.Context, name, email, message string) bool {
	key, to := os.Getenv("RESEND_API_KEY"), os.Getenv("CONTACT_TO")
	if key == "" || to == "" {
		log.Printf("contact: RESEND_API_KEY or CONTACT_TO is not set")
		return false
	}
	from := os.Getenv("CONTACT_FROM")
	if from == "" {
		from = "WoWCensus contact <onboarding@resend.dev>"
	}
	payload, _ := json.Marshal(map[string]any{"from": from, "to": []string{to}, "reply_to": email,
		"subject": "WoWCensus contact: " + name, "text": "From: " + name + " <" + email + ">\n\n" + message + "\n"})
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("contact: %v", err)
		return false
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var b [300]byte
		n, _ := res.Body.Read(b[:])
		log.Printf("contact: Resend returned %d: %s", res.StatusCode, b[:n])
		return false
	}
	return true
}

func validEmail(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && strings.Contains(s[strings.LastIndex(s, "@"):], ".")
}
