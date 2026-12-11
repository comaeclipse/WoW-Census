package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Profile aggregates are the class and race pages' rows. They are written by
// the serve_class_race consumer. A missing table is an empty page, not a 500.

type ProfileBuild struct {
	Race, ClassFile, Tree, Provenance string
	N                                  int
}

type ProfileLevel struct {
	Race, ClassFile, Tree string
	Level, N              int
}

type ProfileTalent struct {
	Race, ClassFile, Tree, Node, Name, Icon string
	Max, N, RankSum                         int
	SpecOnly                                bool
}

type ProfilePoints struct {
	Race, ClassFile, Tree string
	Points                int
}

type ProfileAggregates struct {
	Builds  []ProfileBuild
	Levels  []ProfileLevel
	Talents []ProfileTalent
	Points  []ProfilePoints
}

func (s *Store) ProfileAggregates(ctx context.Context, edition string) (ProfileAggregates, error) {
	var out ProfileAggregates
	err := s.readOnly(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT race, class_file, tree, provenance, n
			FROM wc_serve.profile_build WHERE edition = $1`, edition)
		if err != nil {
			return err
		}
		for rows.Next() {
			var b ProfileBuild
			if err := rows.Scan(&b.Race, &b.ClassFile, &b.Tree, &b.Provenance, &b.N); err != nil {
				rows.Close()
				return err
			}
			out.Builds = append(out.Builds, b)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT race, class_file, tree, level, n
			FROM wc_serve.profile_level WHERE edition = $1 ORDER BY level`, edition)
		if err != nil {
			return err
		}
		for rows.Next() {
			var l ProfileLevel
			if err := rows.Scan(&l.Race, &l.ClassFile, &l.Tree, &l.Level, &l.N); err != nil {
				rows.Close()
				return err
			}
			out.Levels = append(out.Levels, l)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT race, class_file, tree, node, name, icon, max_rank, n, rank_sum, spec_only
			FROM wc_serve.profile_talent WHERE edition = $1`, edition)
		if err != nil {
			return err
		}
		for rows.Next() {
			var t ProfileTalent
			if err := rows.Scan(&t.Race, &t.ClassFile, &t.Tree, &t.Node, &t.Name, &t.Icon, &t.Max, &t.N, &t.RankSum, &t.SpecOnly); err != nil {
				rows.Close()
				return err
			}
			out.Talents = append(out.Talents, t)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT race, class_file, tree, points FROM wc_serve.profile_points WHERE edition = $1`, edition)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p ProfilePoints
			if err := rows.Scan(&p.Race, &p.ClassFile, &p.Tree, &p.Points); err != nil {
				return err
			}
			out.Points = append(out.Points, p)
		}
		return rows.Err()
	})
	if missingTable(err) {
		return ProfileAggregates{}, nil
	}
	return out, err
}
