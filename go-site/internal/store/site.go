package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// The site's own writable state: form sessions, the shoutbox and blog comments. Production keeps these
// in a SQLite file beside PHP (src/shoutbox-db.php, src/blog-comments.php); here they are PostgreSQL tables.

const siteSchema = `
CREATE TABLE IF NOT EXISTS web_sessions (
  id         text        NOT NULL,
  scope      text        NOT NULL,
  csrf       text        NOT NULL DEFAULT '',
  answer     text        NOT NULL DEFAULT '',
  issued_at  bigint      NOT NULL DEFAULT 0,
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (id, scope)
);
CREATE TABLE IF NOT EXISTS shoutbox_entries (
  id          bigserial PRIMARY KEY,
  name        text    NOT NULL,
  message     text    NOT NULL,
  poster_hash text    NOT NULL,
  created_at  bigint  NOT NULL,
  censored    boolean NOT NULL DEFAULT false,
  hidden_at   bigint
);
CREATE INDEX IF NOT EXISTS shoutbox_entries_poster ON shoutbox_entries (poster_hash, created_at DESC);
CREATE TABLE IF NOT EXISTS shoutbox_timeouts (
  poster_hash text PRIMARY KEY,
  until       bigint NOT NULL,
  timeouts    integer NOT NULL
);
CREATE TABLE IF NOT EXISTS shoutbox_bans (
  poster_hash text PRIMARY KEY,
  reason      text   NOT NULL DEFAULT '',
  created_at  bigint NOT NULL
);
CREATE TABLE IF NOT EXISTS blog_comments (
  id          bigserial PRIMARY KEY,
  post_id     integer NOT NULL,
  name        text    NOT NULL,
  message     text    NOT NULL,
  poster_hash text    NOT NULL,
  created_at  bigint  NOT NULL,
  hidden_at   bigint
);
CREATE INDEX IF NOT EXISTS blog_comments_post ON blog_comments (post_id, created_at);
CREATE INDEX IF NOT EXISTS blog_comments_poster ON blog_comments (poster_hash, created_at DESC);
`

// EnsureSiteTables creates the writable tables when they are missing.
func (s *Store) EnsureSiteTables(ctx context.Context) error {
	_, err := s.site.Exec(ctx, siteSchema)
	if err == nil {
		_, err = s.site.Exec(ctx, `DELETE FROM web_sessions WHERE updated_at < now() - interval '2 days'`)
	}
	return err
}

// FormSession is one visitor's state for one form: its CSRF token and the current human-check answer.
type FormSession struct {
	CSRF, Answer string
	Issued       int64
}

func (s *Store) GetSession(ctx context.Context, id, scope string) (FormSession, error) {
	var f FormSession
	err := s.site.QueryRow(ctx, `SELECT csrf, answer, issued_at FROM web_sessions WHERE id = $1 AND scope = $2`, id, scope).
		Scan(&f.CSRF, &f.Answer, &f.Issued)
	if errors.Is(err, pgx.ErrNoRows) {
		return FormSession{}, nil
	}
	return f, err
}

func (s *Store) SaveSession(ctx context.Context, id, scope string, f FormSession) error {
	_, err := s.site.Exec(ctx, `INSERT INTO web_sessions (id, scope, csrf, answer, issued_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (id, scope) DO UPDATE SET csrf = excluded.csrf, answer = excluded.answer, issued_at = excluded.issued_at, updated_at = now()`,
		id, scope, f.CSRF, f.Answer, f.Issued)
	return err
}

type Shout struct {
	ID            int64
	Name, Message string
	CreatedAt     int64
}

// Shouts is the newest 50 visible shouts, oldest first.
func (s *Store) Shouts(ctx context.Context) ([]Shout, error) {
	rows, err := s.site.Query(ctx, `SELECT id, name, message, created_at FROM (
		SELECT id, name, message, created_at FROM shoutbox_entries WHERE hidden_at IS NULL ORDER BY created_at DESC, id DESC LIMIT 50) t
		ORDER BY created_at, id`)
	return collect(rows, err, func(r pgx.Rows) (Shout, error) {
		var x Shout
		return x, r.Scan(&x.ID, &x.Name, &x.Message, &x.CreatedAt)
	})
}

// ShoutRules is what PostShout needs to decide on a shout.
type ShoutRules struct {
	Cooldown, Strikes int64
	Timeout           func(previous int) int // minutes for the poster's next timeout
}

// PostShout applies the ban, timeout, cooldown and filtered-streak rules of src/shoutbox.php, then
// stores the shout. It returns the visitor-facing error, or "" when the shout was saved.
func (s *Store) PostShout(ctx context.Context, poster, name, message string, censored bool, now int64, rules ShoutRules, duration func(int64) string) (string, error) {
	tx, err := s.site.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('shoutbox:' || $1))`, poster); err != nil {
		return "", err
	}
	var until, timeouts int64
	_ = tx.QueryRow(ctx, `SELECT until, timeouts FROM shoutbox_timeouts WHERE poster_hash = $1`, poster).Scan(&until, &timeouts)
	var last *int64
	_ = tx.QueryRow(ctx, `SELECT created_at FROM shoutbox_entries WHERE poster_hash = $1 ORDER BY created_at DESC LIMIT 1`, poster).Scan(&last)
	var banned bool
	_ = tx.QueryRow(ctx, `SELECT true FROM shoutbox_bans WHERE poster_hash = $1`, poster).Scan(&banned)
	msg := ""
	switch {
	case banned:
		msg = "You are banned from the shoutbox."
	case until > now:
		msg = "You are timed out for " + duration(until-now) + " more."
	case last != nil && now-*last < rules.Cooldown:
		msg = "Please wait 60 seconds between shouts."
	default:
		if censored {
			rows, err := tx.Query(ctx, `SELECT censored FROM shoutbox_entries WHERE poster_hash = $1 ORDER BY created_at DESC LIMIT $2`, poster, rules.Strikes-1)
			flags, err := collect(rows, err, func(r pgx.Rows) (bool, error) {
				var b bool
				return b, r.Scan(&b)
			})
			if err != nil {
				return "", err
			}
			all := int64(len(flags)) == rules.Strikes-1
			for _, f := range flags {
				all = all && f
			}
			if all {
				minutes := rules.Timeout(int(timeouts))
				if _, err := tx.Exec(ctx, `INSERT INTO shoutbox_timeouts (poster_hash, until, timeouts) VALUES ($1, $2, 1)
					ON CONFLICT (poster_hash) DO UPDATE SET until = excluded.until, timeouts = shoutbox_timeouts.timeouts + 1`,
					poster, now+int64(minutes)*60); err != nil {
					return "", err
				}
				msg = "Too many filtered words in a row. You are timed out for " + itoa(minutes) + " minutes."
			}
		}
		if msg == "" {
			if _, err := tx.Exec(ctx, `INSERT INTO shoutbox_entries (name, message, poster_hash, created_at, censored) VALUES ($1, $2, $3, $4, $5)`,
				name, message, poster, now, censored); err != nil {
				return "", err
			}
		}
	}
	return msg, tx.Commit(ctx)
}

type BlogComment struct {
	ID            int64
	Name, Message string
	CreatedAt     int64
}

func (s *Store) BlogComments(ctx context.Context, postID int) ([]BlogComment, error) {
	rows, err := s.site.Query(ctx, `SELECT id, name, message, created_at FROM blog_comments
		WHERE post_id = $1 AND hidden_at IS NULL ORDER BY created_at, id LIMIT 500`, postID)
	return collect(rows, err, func(r pgx.Rows) (BlogComment, error) {
		var x BlogComment
		return x, r.Scan(&x.ID, &x.Name, &x.Message, &x.CreatedAt)
	})
}

// PostBlogComment stores a comment unless the poster is banned or commented within cooldown seconds.
func (s *Store) PostBlogComment(ctx context.Context, postID int, poster, name, message string, cooldown int64) (string, error) {
	tx, err := s.site.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('blog:' || $1))`, poster); err != nil {
		return "", err
	}
	var banned bool
	_ = tx.QueryRow(ctx, `SELECT true FROM shoutbox_bans WHERE poster_hash = $1`, poster).Scan(&banned)
	var last *int64
	_ = tx.QueryRow(ctx, `SELECT created_at FROM blog_comments WHERE poster_hash = $1 ORDER BY created_at DESC LIMIT 1`, poster).Scan(&last)
	now := time.Now().Unix()
	switch {
	case banned:
		return "You are banned from commenting.", tx.Commit(ctx)
	case last != nil && now-*last < cooldown:
		return "Please wait 60 seconds between comments.", tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO blog_comments (post_id, name, message, poster_hash, created_at) VALUES ($1, $2, $3, $4, $5)`,
		postID, name, message, poster, now); err != nil {
		return "", err
	}
	return "", tx.Commit(ctx)
}

// ForeverCharacterIDForSlug maps an old /forever/characters/<region>/<slug>/ URL to the page id.
func (s *Store) ForeverCharacterIDForSlug(ctx context.Context, region, slug string) (string, error) {
	var id string
	err := s.site.QueryRow(ctx, `SELECT public_id FROM forever_armory_profiles WHERE region = $1 AND lower(slug) = lower($2)
		ORDER BY fetched_at DESC LIMIT 1`, region, slug).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) || missingTable(err) {
		return "", nil
	}
	return id, err
}
