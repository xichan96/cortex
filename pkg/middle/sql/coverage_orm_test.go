package sql

import (
	"context"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestBaseOprOprResolvesDatabase(t *testing.T) {
	db, opr := newOprFixture(t)

	// Without a context database, Opr snapshots the receiver's database.
	resolved := opr.Opr(context.Background())
	if resolved == nil {
		t.Fatal("Opr() returned nil")
	}
	if resolved.db != db {
		t.Fatalf("Opr().db = %p, want the receiver database %p", resolved.db, db)
	}

	// A context database still wins.
	ctxDB := &gorm.DB{}
	fromCtx := opr.Opr(context.WithValue(context.Background(), dbKey, ctxDB))
	if fromCtx.db != ctxDB {
		t.Fatalf("Opr(ctx).db = %p, want the context database %p", fromCtx.db, ctxDB)
	}
}

func TestBaseOprJoinEmptyConditionIsNoop(t *testing.T) {
	db, opr := newOprFixture(t)

	for _, cond := range []any{"", "   "} {
		sqlStr := db.ToSQL(func(tx *gorm.DB) *gorm.DB {
			var rows []oprRecord
			return tx.Scopes(opr.Join("opr_teams", cond)).Find(&rows)
		})
		if strings.Contains(sqlStr, "JOIN") {
			t.Fatalf("Join(%q) rendered a JOIN: %q", cond, sqlStr)
		}
	}
}

func TestBaseOprOrderAcceptsString(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []oprRecord
	if err := db.Scopes(opr.Order("age DESC")).Find(&rows).Error; err != nil {
		t.Fatalf("Find: %v", err)
	}
	if got := recordNames(rows); len(got) != 3 || got[0] != "a2" {
		t.Fatalf("order = %v, want the oldest-first descending result [a2 a1 p1]", got)
	}
}

func TestBaseOprDistinctUnknownArgumentIsNoop(t *testing.T) {
	db, opr := newOprFixture(t)

	sqlStr := db.ToSQL(func(tx *gorm.DB) *gorm.DB {
		var rows []oprRecord
		return tx.Scopes(opr.Distinct(42)).Find(&rows)
	})
	if strings.Contains(sqlStr, "DISTINCT") {
		t.Fatalf("SQL = %q, want no DISTINCT for an unsupported argument", sqlStr)
	}

	var rows []oprRecord
	if err := db.Scopes(opr.Distinct(42)).Find(&rows).Error; err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
}

func TestBaseOprGroupVariants(t *testing.T) {
	db, opr := newOprFixture(t)

	cases := []struct {
		name  string
		group []any
	}{
		{name: "nil and string", group: []any{nil, "status"}},
		{name: "string slice", group: []any{[]string{"status", "age"}}},
		{name: "expression", group: []any{clause.Expr{SQL: "status"}}},
		{name: "unqualified column", group: []any{clause.Column{Name: "status"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sqlStr := db.ToSQL(func(tx *gorm.DB) *gorm.DB {
				var rows []struct{ Status string }
				return tx.Model(&oprRecord{}).Select("status").Scopes(opr.Group(tc.group...)).Find(&rows)
			})
			if !strings.Contains(sqlStr, "GROUP BY") {
				t.Fatalf("SQL = %q, want GROUP BY", sqlStr)
			}
		})
	}

	// Nil, blank and unsupported entries collapse to a no-op.
	sqlStr := db.ToSQL(func(tx *gorm.DB) *gorm.DB {
		var rows []oprRecord
		return tx.Scopes(opr.Group(nil, "", 42)).Find(&rows)
	})
	if strings.Contains(sqlStr, "GROUP BY") {
		t.Fatalf("SQL = %q, want no GROUP BY for empty arguments", sqlStr)
	}
}

func TestBaseOprSelectVariants(t *testing.T) {
	db, opr := newOprFixture(t)

	sqlStr := db.ToSQL(func(tx *gorm.DB) *gorm.DB {
		var rows []oprRecord
		return tx.Scopes(opr.Select(
			nil,
			[]string{"status", "age"},
			clause.Column{Name: "*"},
		)).Find(&rows)
	})
	for _, want := range []string{"status", "age", "*"} {
		if !strings.Contains(sqlStr, want) {
			t.Fatalf("SQL = %q, want %q", sqlStr, want)
		}
	}
}
