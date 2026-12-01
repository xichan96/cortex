package sql

import (
	"context"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	JoinTypeInner = "INNER"
	JoinTypeLeft  = "LEFT"
	JoinTypeRight = "RIGHT"

	defaultPage     = 1
	defaultPageSize = 10
)

// Corm 把常用的 GORM 查询构造封装成可以传给 db.Scopes 的查询片段。
//
// 所有参数都是 GORM 原生类型：
//   - string：原样嵌入 SQL（可以是完整条件，例如 "age > 18"）；
//   - clause.Expression：clause.Expr、clause.Eq 等，可直接带绑定参数；
//   - clause.Column：列引用，用于 Select/Order/Distinct/Group；
//   - clause.OrderByColumn、clause.OrderBy：仅用于 Order。
//
// Where/Having 还会接受 GORM 支持的 map/struct 条件。占位符需要自己带参数，
// 例如 clause.Expr{SQL: "name = ?", Vars: []any{"jinzhu"}}；单独的字符串
// 不会被二次拆解。
type Corm interface {
	Where(where ...any) func(*gorm.DB) *gorm.DB
	Or(exprs ...any) func(db *gorm.DB) *gorm.DB
	Select(selects ...any) func(*gorm.DB) *gorm.DB
	Page(page, pageSize int) func(*gorm.DB) *gorm.DB
	Order(orders ...any) func(*gorm.DB) *gorm.DB
	Join(table string, on any) func(*gorm.DB) *gorm.DB
	LeftJoin(table string, on any) func(*gorm.DB) *gorm.DB
	RightJoin(table string, on any) func(*gorm.DB) *gorm.DB
	Distinct(distinct ...any) func(*gorm.DB) *gorm.DB
	Group(group ...any) func(*gorm.DB) *gorm.DB
	Having(having ...any) func(*gorm.DB) *gorm.DB
}

type BaseOpr struct {
	db *gorm.DB
}

func (b *BaseOpr) DB(ctx context.Context) *gorm.DB {
	val := ctx.Value(dbKey)
	if val == nil {
		if b.db != nil {
			return b.db
		}
		if resolve := getDefaultDB(); resolve != nil {
			return resolve()
		}
		return nil
	}
	// A malformed context value must not panic the caller; treat it like an
	// unavailable database so callers can surface their own error.
	db, ok := val.(*gorm.DB)
	if !ok {
		return nil
	}
	return db
}

func (b *BaseOpr) SilentDB(ctx context.Context) *gorm.DB {
	db := b.DB(ctx)
	if db == nil {
		return nil
	}
	return db.Session(&gorm.Session{Logger: SilentLogger})
}

func (b *BaseOpr) Opr(ctx context.Context) *BaseOpr {
	return &BaseOpr{
		db: b.DB(ctx),
	}
}

func (b *BaseOpr) NewDB() *gorm.DB {
	if resolve := getDefaultDB(); resolve != nil {
		return resolve()
	}
	return nil
}

// Where 把每个条件作为独立子句追加（AND 语义），与 GORM 的 db.Where 一致。
func (b *BaseOpr) Where(where ...any) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		for _, expr := range where {
			db = db.Where(expr)
		}
		return db
	}
}

// Or 把多个条件合并为一个 OR 分组：db.Where(a).Or(b) 生成 (a OR b)。
func (b *BaseOpr) Or(exprs ...any) func(db *gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		switch len(exprs) {
		case 0:
			return db
		case 1:
			return db.Where(exprs[0])
		}
		// A fresh statement keeps the OR branch isolated from the caller's
		// clauses without depending on a configured default database.
		orDB := db.Session(&gorm.Session{NewDB: true}).Where(exprs[0])
		for _, expr := range exprs[1:] {
			orDB = orDB.Or(expr)
		}
		return db.Where(orDB)
	}
}

func (b *BaseOpr) Page(page, pageSize int) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		if page <= 0 {
			page = defaultPage
		}
		if pageSize <= 0 {
			pageSize = defaultPageSize
		}
		return db.Offset((page - 1) * pageSize).Limit(pageSize)
	}
}

// Select 接受列名（string）、clause.Column 或 clause.Expression。
func (b *BaseOpr) Select(selects ...any) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		parts := buildColumnList(db, selects)
		if len(parts) == 0 {
			return db
		}
		return db.Select(strings.Join(parts, ", "))
	}
}

// Join 接受完整 ON 条件：字符串，或 clause.Expression（如 clause.Expr）。
func (b *BaseOpr) Join(table string, on any) func(db *gorm.DB) *gorm.DB {
	return b.joins(JoinTypeInner, table, on)
}

// LeftJoin adds a LEFT JOIN using the comparison expression.
func (b *BaseOpr) LeftJoin(table string, on any) func(db *gorm.DB) *gorm.DB {
	return b.joins(JoinTypeLeft, table, on)
}

// RightJoin adds a RIGHT JOIN using the comparison expression.
func (b *BaseOpr) RightJoin(table string, on any) func(db *gorm.DB) *gorm.DB {
	return b.joins(JoinTypeRight, table, on)
}

func (b *BaseOpr) joins(joinType string, table string, on any) func(db *gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		var cond string
		switch v := on.(type) {
		case string:
			cond = v
		case clause.Expression:
			cond = buildExpressionSQL(db, v)
		default:
			return db
		}
		if strings.TrimSpace(cond) == "" {
			return db
		}
		return db.Joins(fmt.Sprintf("%s JOIN %s ON %s", joinType, table, cond))
	}
}

// Order 接受 "column DESC" 字符串、clause.Column、clause.OrderByColumn、
// clause.OrderBy 或 clause.Expression。
func (b *BaseOpr) Order(orders ...any) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		for _, order := range orders {
			switch v := order.(type) {
			case string:
				db = db.Order(v)
			case clause.Column:
				db = db.Order(clause.OrderByColumn{Column: v})
			case clause.OrderByColumn, clause.OrderBy:
				db = db.Order(v)
			case clause.Expression:
				db = db.Order(buildExpressionSQL(db, v))
			}
		}
		return db
	}
}

// Distinct 接受列名、clause.Column 或 clause.Expression；无参数时只标记 DISTINCT。
func (b *BaseOpr) Distinct(distinct ...any) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		if len(distinct) == 0 {
			return db.Distinct()
		}
		parts := buildColumnList(db, distinct)
		if len(parts) == 0 {
			return db
		}
		return db.Distinct(strings.Join(parts, ", "))
	}
}

// Group 接受列名、clause.Column 或 clause.Expression。
//
// clause.Column 渲染成未加引号的 table.column，交给 gorm.Group 统一加引号；
// 其他片段（表达式、原始字符串）由 gorm.Group 按 raw SQL 处理。
func (b *BaseOpr) Group(group ...any) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		parts := make([]string, 0, len(group))
		for _, item := range group {
			switch v := item.(type) {
			case nil:
				continue
			case string:
				if v = strings.TrimSpace(v); v != "" {
					parts = append(parts, v)
				}
			case []string:
				if len(v) > 0 {
					parts = append(parts, strings.Join(v, ", "))
				}
			case clause.Column:
				parts = append(parts, columnRef(v))
			case clause.Expression:
				parts = append(parts, buildExpressionSQL(db, v))
			}
		}
		if len(parts) == 0 {
			return db
		}
		return db.Group(strings.Join(parts, ", "))
	}
}

// columnRef 返回未加引号的 table.column，供 gorm.Group 自行加引号。
func columnRef(col clause.Column) string {
	if col.Table == "" {
		return col.Name
	}
	return col.Table + "." + col.Name
}

// Having 返回 GORM 的 HAVING scope。空参会安全地退化为 no-op：GORM 的
// db.Having() 在无参数时会越界取值（having[0]），因此这里先做长度检查。
func (b *BaseOpr) Having(having ...any) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		if len(having) == 0 {
			return db
		}
		return db.Having(having[0], having[1:]...)
	}
}

// buildColumnList 把 Select/Distinct/Group 的参数渲染成 SQL 片段。
// 不认识或为空的参数会被跳过，保证常见用法可以混合使用。
func buildColumnList(db *gorm.DB, items []any) []string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		switch v := item.(type) {
		case nil:
			continue
		case string:
			if v = strings.TrimSpace(v); v != "" {
				parts = append(parts, v)
			}
		case []string:
			if len(v) > 0 {
				parts = append(parts, strings.Join(v, ", "))
			}
		case clause.Column:
			parts = append(parts, quoteColumn(db, v))
		case clause.Expression:
			parts = append(parts, buildExpressionSQL(db, v))
		}
	}
	return parts
}

// quoteColumn 按方言的引用规则渲染列名，例如 `table`.`column`。
func quoteColumn(db *gorm.DB, col clause.Column) string {
	stmt := &gorm.Statement{DB: db, Table: db.Statement.Table, Schema: db.Statement.Schema}
	if col.Name == "*" {
		if col.Table == "" {
			return "*"
		}
		return stmt.Quote(clause.Table{Name: col.Table}) + ".*"
	}
	return stmt.Quote(col)
}

// buildExpressionSQL 渲染表达式并把绑定参数内联成最终 SQL。
// clause.Column 参数会渲染成带引号的列名，其余参数按方言转义。
func buildExpressionSQL(db *gorm.DB, expr clause.Expression) string {
	stmt := &gorm.Statement{DB: db, Table: db.Statement.Table, Schema: db.Statement.Schema}
	expr.Build(stmt)
	return db.Dialector.Explain(stmt.SQL.String(), stmt.Vars...)
}
