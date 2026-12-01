package sql

import (
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type oprTeam struct {
	ID   uint
	Name string
}

func (oprTeam) TableName() string { return "opr_teams" }

type oprRecord struct {
	ID     uint
	Name   string
	Status string
	Age    int
	TeamID uint
}

func (oprRecord) TableName() string { return "opr_records" }

func newOprFixture(t *testing.T) (*gorm.DB, *BaseOpr) {
	t.Helper()
	db := openTestDB(t)
	if err := db.AutoMigrate(&oprTeam{}, &oprRecord{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}

	teams := []oprTeam{{Name: "alpha"}, {Name: "beta"}}
	if err := db.Create(&teams).Error; err != nil {
		t.Fatalf("create teams: %v", err)
	}
	records := []oprRecord{
		{Name: "a1", Status: "active", Age: 20, TeamID: teams[0].ID},
		{Name: "a2", Status: "active", Age: 30, TeamID: teams[1].ID},
		{Name: "p1", Status: "pending", Age: 17, TeamID: teams[0].ID},
	}
	if err := db.Create(&records).Error; err != nil {
		t.Fatalf("create records: %v", err)
	}
	return db, NewBaseOpr(db)
}

func recordNames(rows []oprRecord) []string {
	names := make([]string, len(rows))
	for i, row := range rows {
		names[i] = row.Name
	}
	return names
}

func statusEq(t *testing.T, status string) clause.Expr {
	t.Helper()
	return clause.Expr{
		SQL:  "? = ?",
		Vars: []any{clause.Column{Table: "opr_records", Name: "status"}, status},
	}
}

func TestBaseOprWhereAcceptsClauseAndString(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []oprRecord
	err := db.Scopes(opr.Where(
		statusEq(t, "active"),
		"age >= 20",
	)).Find(&rows).Error
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if got := recordNames(rows); len(got) != 2 {
		t.Fatalf("rows = %v, want two active records aged >= 20", got)
	}
}

func TestBaseOprWhereEmptyIsNoop(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []oprRecord
	if err := db.Scopes(opr.Where()).Find(&rows).Error; err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3 (Where() must not filter)", len(rows))
	}
}

func TestBaseOprOrGroupsConditions(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []oprRecord
	err := db.Scopes(opr.Or(
		statusEq(t, "active"),
		statusEq(t, "pending"),
	)).Find(&rows).Error
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3 (active OR pending)", len(rows))
	}

	// A single OR argument behaves like Where, and zero arguments is a no-op.
	var single []oprRecord
	if err := db.Scopes(opr.Or(statusEq(t, "pending"))).Find(&single).Error; err != nil {
		t.Fatalf("Find single: %v", err)
	}
	if len(single) != 1 || single[0].Name != "p1" {
		t.Fatalf("single OR rows = %v, want [p1]", recordNames(single))
	}

	var none []oprRecord
	if err := db.Scopes(opr.Or()).Find(&none).Error; err != nil {
		t.Fatalf("Find empty: %v", err)
	}
	if len(none) != 3 {
		t.Fatalf("empty OR rows = %d, want 3", len(none))
	}
}

func TestBaseOprOrKeepsExistingConditions(t *testing.T) {
	db, opr := newOprFixture(t)

	sqlStr := db.ToSQL(func(tx *gorm.DB) *gorm.DB {
		var rows []oprRecord
		return tx.Scopes(
			opr.Where("age >= 20"),
			opr.Or(statusEq(t, "active"), statusEq(t, "pending")),
		).Find(&rows)
	})
	if !strings.Contains(sqlStr, " OR ") {
		t.Fatalf("SQL = %q, want an OR group", sqlStr)
	}
	if !strings.Contains(sqlStr, "age >= 20") {
		t.Fatalf("SQL = %q, want the pre-existing WHERE condition kept", sqlStr)
	}
}

func TestBaseOprSelectColumnAndRaw(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []oprRecord
	err := db.Scopes(opr.Select(
		clause.Column{Table: "opr_records", Name: "name"},
		"age",
	)).Find(&rows).Error
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	for _, row := range rows {
		if row.Name == "" || row.Age == 0 {
			t.Fatalf("row = %+v, want name and age populated", row)
		}
		if row.Status != "" || row.TeamID != 0 {
			t.Fatalf("row = %+v, want unselected columns left empty", row)
		}
	}
}

func TestBaseOprSelectTableStar(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []oprRecord
	err := db.Model(&oprRecord{}).
		Scopes(opr.Select(clause.Column{Table: "opr_records", Name: "*"})).
		Find(&rows).Error
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(rows) != 3 || rows[0].Status == "" {
		t.Fatalf("rows = %+v, want all columns via table.*", rows)
	}
}

func TestBaseOprSelectExpressionWithColumnVar(t *testing.T) {
	db, opr := newOprFixture(t)

	var agg struct {
		Total  int64
		MaxAge int
	}
	err := db.Model(&oprRecord{}).Scopes(opr.Select(
		clause.Expr{SQL: "COUNT(*) AS total"},
		clause.Expr{SQL: "MAX(?) AS max_age", Vars: []any{clause.Column{Table: "opr_records", Name: "age"}}},
	)).Scan(&agg).Error
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if agg.Total != 3 || agg.MaxAge != 30 {
		t.Fatalf("agg = %+v, want total 3 and max age 30", agg)
	}
}

func TestBaseOprSelectUnknownTypeIsIgnored(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []oprRecord
	if err := db.Scopes(opr.Select(42)).Find(&rows).Error; err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(rows) != 3 || rows[0].Status == "" {
		t.Fatalf("rows = %+v, want all columns selected when no valid item is given", rows)
	}
}

func TestBaseOprOrderForms(t *testing.T) {
	db, opr := newOprFixture(t)

	cases := []struct {
		name   string
		orders []any
		want   []string
	}{
		{
			name:   "clause.Column",
			orders: []any{clause.Column{Table: "opr_records", Name: "age"}},
			want:   []string{"p1", "a1", "a2"},
		},
		{
			name: "clause.Expr desc",
			orders: []any{clause.Expr{
				SQL:  "? DESC",
				Vars: []any{clause.Column{Name: "age"}},
			}},
			want: []string{"a2", "a1", "p1"},
		},
		{
			name: "clause.OrderByColumn",
			orders: []any{clause.OrderByColumn{
				Column: clause.Column{Name: "name"},
				Desc:   true,
			}},
			want: []string{"p1", "a2", "a1"},
		},
		{
			name: "multiple keys",
			orders: []any{
				clause.Column{Name: "status"},
				clause.OrderByColumn{Column: clause.Column{Name: "age"}, Desc: true},
			},
			want: []string{"a2", "a1", "p1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var rows []oprRecord
			if err := db.Scopes(opr.Order(tc.orders...)).Find(&rows).Error; err != nil {
				t.Fatalf("Find: %v", err)
			}
			if got := recordNames(rows); strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("order = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestBaseOprJoinExecutes(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []struct {
		Name string
		Team string
	}
	err := db.Model(&oprRecord{}).
		Select("opr_records.name AS name, opr_teams.name AS team").
		Scopes(opr.Join("opr_teams", clause.Expr{
			SQL: "? = ?",
			Vars: []any{
				clause.Column{Table: "opr_records", Name: "team_id"},
				clause.Column{Table: "opr_teams", Name: "id"},
			},
		})).
		Scan(&rows).Error
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3 joined records", len(rows))
	}
	teams := map[string]string{}
	for _, row := range rows {
		teams[row.Name] = row.Team
	}
	if teams["a1"] != "alpha" || teams["a2"] != "beta" || teams["p1"] != "alpha" {
		t.Fatalf("teams = %v, want a1/p1 -> alpha and a2 -> beta", teams)
	}
}

func TestBaseOprJoinAcceptsStringCondition(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []oprRecord
	err := db.Model(&oprRecord{}).
		Scopes(opr.Join("opr_teams", "opr_records.team_id = opr_teams.id")).
		Find(&rows).Error
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
}

func TestBaseOprJoinTypesRender(t *testing.T) {
	db, opr := newOprFixture(t)

	on := clause.Expr{
		SQL: "? = ?",
		Vars: []any{
			clause.Column{Table: "opr_records", Name: "team_id"},
			clause.Column{Table: "opr_teams", Name: "id"},
		},
	}
	cases := []struct {
		name  string
		scope func(*gorm.DB) *gorm.DB
		want  string
	}{
		{"inner", opr.Join("opr_teams", on), "INNER JOIN opr_teams ON"},
		{"left", opr.LeftJoin("opr_teams", on), "LEFT JOIN opr_teams ON"},
		{"right", opr.RightJoin("opr_teams", on), "RIGHT JOIN opr_teams ON"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sqlStr := db.ToSQL(func(tx *gorm.DB) *gorm.DB {
				var rows []oprRecord
				return tx.Scopes(tc.scope).Find(&rows)
			})
			if !strings.Contains(sqlStr, tc.want) {
				t.Fatalf("SQL = %q, want %q", sqlStr, tc.want)
			}
			if !strings.Contains(sqlStr, "`opr_records`.`team_id` = `opr_teams`.`id`") {
				t.Fatalf("SQL = %q, want quoted join columns", sqlStr)
			}
		})
	}
}

func TestBaseOprJoinIgnoresUnsupportedCondition(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []oprRecord
	if err := db.Scopes(opr.Join("opr_teams", 42)).Find(&rows).Error; err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3 (invalid join is a no-op)", len(rows))
	}
}

func TestBaseOprDistinct(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []struct{ Status string }
	err := db.Model(&oprRecord{}).
		Scopes(opr.Distinct(clause.Column{Table: "opr_records", Name: "status"})).
		Scan(&rows).Error
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("distinct statuses = %v, want 2", rows)
	}
	seen := map[string]bool{}
	for _, row := range rows {
		seen[row.Status] = true
	}
	if !seen["active"] || !seen["pending"] {
		t.Fatalf("distinct statuses = %v, want active and pending", rows)
	}
}

func TestBaseOprDistinctWithoutColumns(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []oprRecord
	if err := db.Scopes(opr.Distinct()).Find(&rows).Error; err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3 distinct records", len(rows))
	}
}

func TestBaseOprGroupAndHaving(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []struct {
		Status string
		Total  int64
	}
	err := db.Model(&oprRecord{}).Scopes(
		opr.Select(
			clause.Column{Table: "opr_records", Name: "status"},
			clause.Expr{SQL: "COUNT(*) AS total"},
		),
		opr.Group(clause.Column{Table: "opr_records", Name: "status"}),
		opr.Having(clause.Expr{SQL: "COUNT(*) > ?", Vars: []any{1}}),
	).Scan(&rows).Error
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(rows) != 1 || rows[0].Status != "active" || rows[0].Total != 2 {
		t.Fatalf("rows = %+v, want one active group with total 2", rows)
	}
}

func TestBaseOprGroupAcceptsString(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []struct {
		Status string
	}
	err := db.Model(&oprRecord{}).Scopes(
		opr.Select("status"),
		opr.Group("status"),
	).Scan(&rows).Error
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("groups = %v, want 2", rows)
	}
}

func TestBaseOprGroupEmptyIsNoop(t *testing.T) {
	db, opr := newOprFixture(t)

	sqlStr := db.ToSQL(func(tx *gorm.DB) *gorm.DB {
		var rows []oprRecord
		return tx.Scopes(opr.Group()).Find(&rows)
	})
	if strings.Contains(sqlStr, "GROUP BY") {
		t.Fatalf("SQL = %q, want no GROUP BY for empty args", sqlStr)
	}
}

func TestBaseOprHavingEmptyIsNoop(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []oprRecord
	if err := db.Scopes(opr.Having()).Find(&rows).Error; err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
}

func TestBaseOprPage(t *testing.T) {
	db, opr := newOprFixture(t)

	var rows []oprRecord
	err := db.Scopes(
		opr.Order(clause.Column{Name: "id"}),
		opr.Page(2, 2),
	).Find(&rows).Error
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != 3 {
		t.Fatalf("page rows = %+v, want only record 3", rows)
	}

	// Non-positive values fall back to the defaults (page 1, size 10).
	var defaults []oprRecord
	if err := db.Scopes(opr.Page(0, 0), opr.Order(clause.Column{Name: "id"})).Find(&defaults).Error; err != nil {
		t.Fatalf("Find defaults: %v", err)
	}
	if len(defaults) != 3 {
		t.Fatalf("default page rows = %d, want 3", len(defaults))
	}
}
