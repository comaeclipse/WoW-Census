package web

import (
	"log"
	"time"
	"unicode/utf8"

	"crypto/rand"
	"embed"
	"encoding/hex"
	"html"
	"math/big"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"wowcensus.io/go-site/internal/store"
)

// /faq.php, /donate.php, /blog.php and /contact, ported from laragon-php/public/{faq,donate,blog}.php and
// src/contact.php as the 2008 skin frames them (Wow2008.php framed_page). Read-only for now: blog comments
// and the contact form's sending (Resend) are not ported, like the shoutbox.

//go:embed data/static/*.html data/blog/*.html
var staticFiles embed.FS

func staticFile(name string) string {
	b, _ := staticFiles.ReadFile("data/static/" + name)
	return string(b)
}

type blogCategory struct{ Slug, Label string }

type blogPost struct {
	ID                                           int
	Date, Category, Title, Body, HTMLFile, Thumb string
	Table                                        [][]string
}

// staticMain is framed.php for a page with no edition.
func staticMain(crumb, art, title, subtitle, styles, body string) string {
	if subtitle == "" {
		subtitle = "WOWCENSUS"
	}
	return "  <main class=\"main w8-framed\">\n    " + string(crumbHTML(nil, crumb, "")) + "\n    " +
		string(bannerHTML(map[string]any{"art": art, "title": title, "subtitle": subtitle})) + "\n\n" + styles + "\n" + body + "  </main>"
}

func (s *Server) renderStatic(w http.ResponseWriter, r *http.Request, title, desc, pageKey, head, main string) {
	page := any(nil)
	if pageKey == "blog" {
		page = "blog"
	}
	robots := ""
	if pageKey == "contact" {
		robots = "noindex"
	}
	s.render(w, r, view{tmpl: "framed", title: title, desc: desc, pageKey: pageKey, head: head, seo: seoNone, robots: robots,
		route: map[string]any{"edition": nil, "page": page},
		body:  framedBody{Title: title, Desc: desc, HTML: main, PageKey: pageKey}})
}

func (s *Server) faqPage(w http.ResponseWriter, r *http.Request) {
	s.renderStatic(w, r, "Frequently Asked Questions – WoWCensus",
		"Answers to common questions about WoWCensus: what it is, where the numbers come from, how current they are and how to get involved.", "faq",
		staticFile("faq_head.html"), staticMain("Frequently Asked Questions", "census", "Frequently Asked Questions", "", "", staticFile("faq.html")))
}

func (s *Server) donatePage(w http.ResponseWriter, r *http.Request) {
	s.renderStatic(w, r, "Support WoWCensus – WoWCensus", "Help cover the monthly cost of running WoWCensus.", "donate",
		staticFile("donate_head.html"), staticMain("Support WoWCensus", "census", "Support WoWCensus", "", "", staticFile("donate.html")))
}

func randInt(lo, hi int64) int64 {
	n, _ := rand.Int(rand.Reader, big.NewInt(hi-lo+1))
	return lo + n.Int64()
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) contactPage(w http.ResponseWriter, r *http.Request) {
	sess := s.session(w, r, "contact", "/contact")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
	name, email, message, errMsg, sent := "", "", "", "", false
	if r.Method == http.MethodPost {
		name, email, message = strings.TrimSpace(r.PostFormValue("name")), strings.TrimSpace(r.PostFormValue("email")), strings.TrimSpace(r.PostFormValue("message"))
		answer, issued := sess.Answer, sess.Issued
		sess.Answer, sess.Issued = "", 0
		age := int64(1 << 62)
		if answer != "" {
			age = time.Now().Unix() - issued
		}
		switch {
		case r.PostFormValue("website") != "" || age < 3:
			sent = true // looks like a bot: pretend it worked, send nothing
		case answer == "" || age > 3600:
			errMsg = "The form expired. Please answer the new question."
		case strings.TrimSpace(r.PostFormValue("captcha")) != answer:
			errMsg = "That answer was wrong. Please try the new question."
		case name == "" || utf8.RuneCountInString(name) > 100 || strings.ContainsAny(name, "\r\n"):
			errMsg = "Please enter your name."
		case !validEmail(email) || len(email) > 254:
			errMsg = "Please enter a valid email address."
		case message == "" || utf8.RuneCountInString(message) > 5000:
			errMsg = "Please write a message (up to 5,000 characters)."
		case contactSend(r.Context(), name, email, message):
			sent = true
		default:
			errMsg = "Your message could not be sent right now. Please try again later."
		}
	}
	q := ""
	if !sent {
		a, b := randInt(2, 9), randInt(2, 9)
		sess.Answer, sess.Issued = strconv.FormatInt(a+b, 10), time.Now().Unix()
		q = "What is " + strconv.FormatInt(a, 10) + " + " + strconv.FormatInt(b, 10) + "?"
	}
	s.saveSession(r.Context(), sess)
	if errMsg != "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
	}
	inner := ""
	if sent {
		inner = `<p>Thanks, your message was sent.</p><p><a href="/">WoWCensus home</a></p>`
	} else {
		if errMsg != "" {
			inner = `<p class="contact-error" role="alert">` + blogEsc(errMsg) + `</p>`
		}
		inner += `<form class="contact" method="post" action="/contact">` +
			`<p><label>Name<br><input name="name" maxlength="100" required value="` + blogEsc(name) + `"></label></p>` +
			`<p><label>Email<br><input name="email" type="email" maxlength="254" required value="` + blogEsc(email) + `"></label></p>` +
			`<p><label>Message<br><textarea name="message" rows="8" maxlength="5000" required>` + blogEsc(message) + `</textarea></label></p>` +
			`<p class="contact-hp" aria-hidden="true"><label>Website<input name="website" tabindex="-1" autocomplete="off"></label></p>` +
			`<p><label>` + blogEsc(q) + `<br><input name="captcha" inputmode="numeric" maxlength="3" required autocomplete="off"></label></p>` +
			`<p><button type="submit">Send</button></p></form>`
	}
	form := `<style>.contact-hp{position:absolute;left:-9999px}.contact input,.contact textarea{width:100%;max-width:520px;box-sizing:border-box}.contact-error{color:#c0392b;font-weight:bold}</style>`
	body := `<div class="wrap"><main><h1 class="iname">Contact</h1>` + inner + `</main></div>`
	s.renderStatic(w, r, "Contact – WoWCensus", "", "contact", "", staticMain("Contact", "contact", "Contact", "", form, body))
}

// ---------------------------------------------------------------- blog

var (
	reBlogPara = regexp.MustCompile(`\r\n\s*\r\n|\n\s*\n|\r\s*\r`)
	reBlogID   = regexp.MustCompile(`^[1-9][0-9]*$`)
	reNewline  = regexp.MustCompile(`\r\n|\n|\r`)
)

func blogEsc(s string) string {
	return strings.NewReplacer("&#34;", "&quot;", "&#39;", "&#039;").Replace(html.EscapeString(s))
}

// nl2br is PHP nl2br($s, false): <br> before every line break.
func nl2br(s string) string {
	return reNewline.ReplaceAllStringFunc(s, func(m string) string { return "<br>" + m })
}

func blogBody(body string, table [][]string) string {
	var out []string
	for _, p := range reBlogPara.Split(strings.TrimSpace(body), -1) {
		if strings.TrimSpace(p) != "" {
			out = append(out, "<p>"+nl2br(blogEsc(strings.TrimSpace(p)))+"</p>")
		}
	}
	if len(table) > 0 {
		cells := func(row []string, tag string) string {
			var b strings.Builder
			b.WriteString("<tr>")
			for _, c := range row {
				b.WriteString("<" + tag + ">" + blogEsc(c) + "</" + tag + ">")
			}
			return b.String() + "</tr>"
		}
		h := `<div class="blog-table-wrap"><table class="blog-table"><thead>` + cells(table[0], "th") + `</thead><tbody>`
		for _, row := range table[1:] {
			h += cells(row, "td")
		}
		h += `</tbody></table></div>`
		at := min(1, len(out))
		out = append(out[:at], append([]string{h}, out[at:]...)...)
	}
	return strings.Join(out, "\n")
}

func blogCategoryLabel(slug string) (string, bool) {
	for _, c := range blogCategories {
		if c.Slug == slug {
			return c.Label, true
		}
	}
	return "", false
}

func blogCategoryLink(p blogPost) string {
	label, ok := blogCategoryLabel(p.Category)
	if !ok {
		return ""
	}
	return ` · <a class="blog-cat" href="/blog.php?category=` + blogEsc(p.Category) + `">` + blogEsc(label) + `</a>`
}

func (s *Server) blogPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("id") == "10" {
		http.Redirect(w, r, "/forever/dungeon/the-deadmines/healing/", http.StatusMovedPermanently)
		return
	}
	posts := append([]blogPost(nil), blogPosts...)
	sort.SliceStable(posts, func(i, j int) bool {
		if posts[i].Date != posts[j].Date {
			return posts[i].Date > posts[j].Date
		}
		return posts[i].ID > posts[j].ID
	})
	_, hasID := q["id"]
	_, hasCat := q["category"]
	id, category := q.Get("id"), q.Get("category")
	status, errMsg := http.StatusOK, ""
	var post *blogPost
	if hasCat {
		if _, ok := blogCategoryLabel(category); !ok {
			status, errMsg = http.StatusNotFound, "Category not found"
		}
	}
	if errMsg == "" && hasID {
		if !reBlogID.MatchString(id) || len(id) > 18 {
			status, errMsg = http.StatusBadRequest, "Invalid post ID"
		} else {
			n, _ := strconv.Atoi(id)
			for i := range posts {
				if posts[i].ID == n {
					post = &posts[i]
				}
			}
			if post == nil {
				status, errMsg = http.StatusNotFound, "Post not found"
			}
		}
	}
	if r.Method == http.MethodPost && post == nil {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var comments []store.BlogComment
	cName, cMessage, cErr := "", "", ""
	var sess *formSession
	if post != nil && errMsg == "" {
		sess = s.session(w, r, "blog", "/blog.php")
		if _, ok := q["captcha"]; ok {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
			if sess.Answer == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.Write(captchaPNG(sess.Answer))
			return
		}
		ctx := r.Context()
		if r.Method == http.MethodPost {
			cName, cMessage = strings.TrimSpace(r.PostFormValue("name")), strings.TrimSpace(r.PostFormValue("message"))
			cErr = s.blogCommentPost(r, sess, post.ID, cName, cMessage)
			if cErr == "" {
				sess.CSRF = ""
				s.saveSession(ctx, sess)
				http.Redirect(w, r, "/blog.php?id="+strconv.Itoa(post.ID)+"&posted="+randHex(4)+"#comments", http.StatusSeeOther)
				return
			}
			status = http.StatusBadRequest
		}
		var err error
		if comments, err = s.store.BlogComments(ctx, post.ID); err != nil {
			log.Printf("blog comments: %v", err)
			cErr = "Comments are temporarily unavailable. Please try again later."
		}
		if sess.CSRF == "" {
			sess.CSRF = randHex(24)
		}
		sess.Answer, sess.Issued = newCaptchaCode(), time.Now().Unix()
		s.saveSession(ctx, sess)
	}
	title := "Updates"
	var b strings.Builder
	b.WriteString("<div class=\"wrap\">\n  \n  <main>\n    ")
	switch {
	case errMsg != "":
		title = errMsg
		b.WriteString(`<section class="panel"><div class="ptitle">Updates</div><h2>` + blogEsc(errMsg) + `</h2><p><a href="/blog.php">Back to updates</a></p></section>`)
	case post != nil:
		title = post.Title
		p := *post
		b.WriteString("      <p><a href=\"/blog.php\">← All updates</a></p>\n      ")
		if p.HTMLFile != "" {
			content, _ := staticFiles.ReadFile("data/blog/" + p.HTMLFile)
			b.WriteString(`<article class="blog-econ-post"><header class="blog-head"><time datetime="` + blogEsc(p.Date) + `">` + blogEsc(p.Date) + `</time>` +
				blogCategoryLink(p) + "\n        <h2>" + blogEsc(p.Title) + "</h2></header>" + string(content) + "</article>\n")
		} else {
			b.WriteString(`<article class="panel blog-post"><div class="ptitle"><time datetime="` + blogEsc(p.Date) + `">` + blogEsc(p.Date) + `</time>` +
				blogCategoryLink(p) + "</div>\n        <h2>" + blogEsc(p.Title) + "</h2>" + blogBody(p.Body, p.Table) + "</article>\n")
		}
		b.WriteString(blogCommentsHTML(p.ID, comments, cName, cMessage, cErr, sess.CSRF, q.Has("posted")))
	default:
		if hasCat {
			title, _ = blogCategoryLabel(category)
			var kept []blogPost
			for _, p := range posts {
				if p.Category == category {
					kept = append(kept, p)
				}
			}
			posts = kept
		}
		cur := func(on bool) string {
			if on {
				return ` aria-current="page"`
			}
			return ""
		}
		b.WriteString(`      <nav class="blog-cats" aria-label="Categories"><a href="/blog.php"` + cur(!hasCat) + `>All</a>`)
		for _, c := range blogCategories {
			b.WriteString(`        <a href="/blog.php?category=` + blogEsc(c.Slug) + `"` + cur(hasCat && category == c.Slug) + `>` + blogEsc(c.Label) + `</a>`)
		}
		b.WriteString("</nav>\n      <div class=\"blog-list\">\n      ")
		if len(posts) == 0 {
			msg := "No updates have been posted yet."
			if hasCat {
				msg = "No posts in this category yet."
			}
			b.WriteString(`<section class="panel"><p>` + msg + `</p></section>`)
		}
		for _, p := range posts {
			pid := strconv.Itoa(p.ID)
			b.WriteString("        <article class=\"panel blog-post\"><div class=\"ptitle\"><time datetime=\"" + blogEsc(p.Date) + "\">" + blogEsc(p.Date) + "</time>" + blogCategoryLink(p) + "</div>\n" +
				"          <h2><a href=\"/blog.php?id=" + pid + "\">" + blogEsc(p.Title) + "</a></h2>" + blogBody(p.Body, p.Table) + "\n" +
				"          <p class=\"blog-comments-link\"><a href=\"/blog.php?id=" + pid + "#comments\">Comments →</a></p></article>\n      ")
		}
		b.WriteString("      </div>\n    ")
	}
	b.WriteString("  </main>\n</div>\n")
	w.Header().Set("Cache-Control", "private, no-store")
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	s.renderStatic(w, r, title+" – WoWCensus", "", "blog", staticFile("blog_head.html"),
		staticMain("Blog", "census", "Blog", "WOWCENSUS · NEWS & ANALYSIS", "", b.String()))
}

func (s *Server) blogCommentPost(r *http.Request, sess *formSession, postID int, name, message string) string {
	answer, issued := sess.Answer, sess.Issued
	sess.Answer, sess.Issued = "", 0
	now := time.Now().Unix()
	switch {
	case sess.CSRF == "" || !sameString(sess.CSRF, r.PostFormValue("csrf")):
		return "The form expired. Please try again."
	case r.PostFormValue("website") != "":
		return "Could not post that comment."
	case answer == "" || now-issued > 3600 || now-issued < 2:
		return "The human check expired. Please try the new one."
	case !sameString(strings.ToUpper(answer), strings.ToUpper(strings.TrimSpace(r.PostFormValue("captcha")))):
		return "The human check answer was incorrect. Please try the new one."
	case name == "" || utf8.RuneCountInString(name) > 32 || badRunes(name, ""):
		return "Use a name of 1–32 characters."
	case message == "" || utf8.RuneCountInString(message) > 1000 || badRunes(message, "\t\n\r"):
		return "Use a comment of 1–1000 characters."
	}
	n, _ := shoutCensor(name)
	m, _ := shoutCensor(message)
	msg, err := s.store.PostBlogComment(r.Context(), postID, voterHash(r), n, m, 60)
	if err != nil {
		log.Printf("blog comments: %v", err)
		return "Comments are temporarily unavailable. Please try again later."
	}
	return msg
}

func blogCommentsHTML(postID int, comments []store.BlogComment, name, message, errMsg, csrf string, posted bool) string {
	pid := strconv.Itoa(postID)
	var b strings.Builder
	b.WriteString(`      <section class="panel blog-comments" id="comments"><div class="ptitle">Comments (` + strconv.Itoa(len(comments)) + `)</div>
        `)
	if posted && errMsg == "" {
		b.WriteString(`<p class="blog-comment-ok">Thanks, your comment was posted.</p>`)
	}
	b.WriteString("\n        ")
	if len(comments) > 0 {
		b.WriteString(`<ol class="blog-comment-list">`)
		for _, c := range comments {
			n, _ := shoutCensor(c.Name)
			m, _ := shoutCensor(c.Message)
			at := time.Unix(c.CreatedAt, 0).UTC()
			b.WriteString(`<li class="blog-comment"><div class="blog-comment-meta"><strong>` + blogEsc(n) + `</strong> · <time datetime="` +
				at.Format("2006-01-02T15:04:05+00:00") + `">` + at.Format("2006-01-02 15:04") + ` UTC</time></div><div class="blog-comment-body">` + nl2br(blogEsc(m)) + `</div></li>`)
		}
		b.WriteString(`</ol>`)
	} else {
		b.WriteString(`<p>No comments yet. Be the first.</p>`)
	}
	b.WriteString(`        <form class="blog-comment-form" method="post" action="/blog.php?id=` + pid + `#comments">
          <h3>Leave a comment</h3>
`)
	if errMsg != "" {
		b.WriteString(`          <p class="blog-comment-error" role="alert">` + blogEsc(errMsg) + "</p>\n")
	}
	b.WriteString(`          <input type="hidden" name="csrf" value="` + blogEsc(csrf) + `">
          <p class="blog-hp" aria-hidden="true"><label>Website <input name="website" tabindex="-1" autocomplete="off"></label></p>
          <p><label>Name<br><input name="name" maxlength="32" required value="` + blogEsc(name) + `"></label></p>
          <p><label>Comment<br><textarea name="message" rows="5" maxlength="1000" required>` + blogEsc(message) + `</textarea></label></p>
          <p><img class="blog-captcha" src="/blog.php?id=` + pid + `&amp;captcha=` + randHex(4) + `" width="180" height="52" alt="Human check: type the characters shown"><br>
            <label>Type the characters above <input name="captcha" maxlength="5" size="6" required autocomplete="off" autocapitalize="characters" spellcheck="false"></label></p>
          <p><button type="submit">Post comment</button></p>
        </form>
      </section>
`)
	return b.String()
}
