package dotsql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"net/http"
	"sync"
	"text/template"
	"time"

	"github.com/infogulch/xtemplate"
)

func init() {
	xtemplate.RegisterProvider("sql", func() xtemplate.Provider { return &DotSQLConfig{} })
}

// WithSQL creates an [xtemplate.Option] that adds a SQL dot provider to the
// config. cfg is copied by value when WithSQL is called; each Instance / Reload
// build gets a fresh [DotSQLConfig]. When cfg.DB is set, the injected handle is
// shared intentionally and not closed on instance retire; otherwise Driver and
// ConnStr are opened on Init and closed on Close.
func WithSQL(cfg DotSQLConfig) xtemplate.Option {
	return func(c *xtemplate.Config) error {
		if cfg.DB == nil && (cfg.Driver == "" || cfg.ConnStr == "") {
			return fmt.Errorf("dotsql: provider %q requires either DB or both Driver and ConnStr", cfg.Name)
		}
		return xtemplate.WithProvider(func() xtemplate.Provider {
			cp := cfg
			return &cp
		})(c)
	}
}

type DotSQLConfig struct {
	DB           *sql.DB        `json:"-"`
	TxOptions    *sql.TxOptions `json:"-"`
	Name         string         `json:"name"`
	Driver       string         `json:"driver"`
	ConnStr      string         `json:"connstr"`
	MaxOpenConns int            `json:"max_open_conns"`

	// closeOnce closes DB when Init opened it via Driver/ConnStr.
	// Injected DBs leave closeOnce nil and are not closed.
	closeOnce func() error
}

var (
	_ xtemplate.DotProvider = &DotSQLConfig{}
	_ xtemplate.Initializer = &DotSQLConfig{}
	_ xtemplate.Finalizer   = &DotSQLConfig{}
	_ xtemplate.Closer      = &DotSQLConfig{}
)

func (d *DotSQLConfig) FieldName() string { return d.Name }
func (d *DotSQLConfig) Prototype() any    { return &DotSQL{} }
func (d *DotSQLConfig) Init(ctx context.Context) error {
	if d.DB != nil {
		return nil
	}
	db, err := sql.Open(d.Driver, d.ConnStr)
	if err != nil {
		return fmt.Errorf("failed to open database with driver name '%s': %w", d.Driver, err)
	}
	db.SetMaxOpenConns(d.MaxOpenConns)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return fmt.Errorf("failed to ping database on open: %w", err)
	}
	d.DB = db
	d.closeOnce = sync.OnceValue(db.Close)
	return nil
}
func (d *DotSQLConfig) Value(_ http.ResponseWriter, r *http.Request) (any, error) {
	return &DotSQL{db: d.DB, log: xtemplate.Logger(r.Context()), ctx: r.Context(), opt: d.TxOptions}, nil
}
func (dp *DotSQLConfig) Finalize(v any, err error) error {
	d := v.(*DotSQL)
	if err != nil {
		return errors.Join(err, d.rollback())
	}
	return errors.Join(err, d.commit())
}
func (d *DotSQLConfig) Close() error {
	if d.closeOnce != nil {
		return d.closeOnce()
	}
	return nil
}

// DotSQL is used to create a dot field value that can query a SQL database. When
// any of its statement executing methods are called, it creates a new
// transaction. When template execution finishes, if there were no errors it
// automatically commits any uncommitted transactions remaining after template
// execution completes, but if there were errors then it calls rollback on the
// transaction.
type DotSQL struct {
	db       *sql.DB
	log      *slog.Logger
	ctx      context.Context
	opt      *sql.TxOptions
	tx       *sql.Tx
	openRows map[*sql.Rows]struct{}
}

func (c *DotSQL) closeOpenRows() {
	for r := range c.openRows {
		_ = r.Close()
		delete(c.openRows, r)
	}
}

func (d *DotSQL) makeTx() (err error) {
	if d.tx == nil {
		d.tx, err = d.db.BeginTx(d.ctx, d.opt)
	}
	return
}

// Exec executes a statement with parameters and returns the raw [sql.Result].
// Note: this can be a bit difficult to use inside a template, consider using
// other methods that provide easier to use return values.
func (c *DotSQL) Exec(query string, params ...any) (result sql.Result, err error) {
	if err = c.makeTx(); err != nil {
		return
	}

	defer func(start time.Time) {
		c.log.Debug("Exec", slog.String("query", query), slog.Any("params", params), slog.Any("error", err), slog.Duration("queryduration", time.Since(start)))
	}(time.Now())

	return c.tx.ExecContext(c.ctx, query, params...)
}

// QueryRows executes a query and returns an iterator that yields one
// map[string]any per result row. Rows are scanned lazily as the sequence is
// consumed instead of being buffered up front, so a `{{range}}` over the result
// only holds a single row in memory at a time.
//
// Errors that occur before iteration starts (opening the transaction, executing
// the query, reading column metadata) are returned directly. Errors that occur
// while scanning rows can't be returned from the iterator, so they are raised
// via panic(template.ExecError{...}); the template engine recovers these and
// returns them from template execution, aborting it just like a normal error
// return would.
func (c *DotSQL) QueryRows(query string, params ...any) (iter.Seq[map[string]any], error) {
	if err := c.makeTx(); err != nil {
		return nil, err
	}

	start := time.Now()
	log := func(err error) {
		c.log.Debug("QueryRows", slog.String("query", query), slog.Any("params", params), slog.Any("error", err), slog.Duration("queryduration", time.Since(start)))
	}

	result, err := c.tx.QueryContext(c.ctx, query, params...)
	if err != nil {
		log(err)
		return nil, fmt.Errorf("failed to execute query: %w", err)
	}

	columns, err := result.Columns()
	if err != nil {
		_ = result.Close()
		log(err)
		return nil, err
	}

	if c.openRows == nil {
		c.openRows = make(map[*sql.Rows]struct{})
	}
	c.openRows[result] = struct{}{}

	return func(yield func(map[string]any) bool) {
		var err error
		defer func() {
			delete(c.openRows, result)
			_ = result.Close()
			log(err)
		}()

		n := len(columns)
		out := make([]any, n)
		for i := range out {
			out[i] = new(any)
		}

		for result.Next() {
			if err = result.Scan(out...); err != nil {
				panic(template.ExecError{Name: "QueryRows", Err: err})
			}
			row := make(map[string]any, n)
			for i, col := range columns {
				row[col] = *out[i].(*any)
			}
			if !yield(row) {
				return
			}
		}
		if err = result.Err(); err != nil {
			panic(template.ExecError{Name: "QueryRows", Err: err})
		}
	}, nil
}

// QueryRow executes a query, which must return one row, and returns it as a
// map[string]any.
func (c *DotSQL) QueryRow(query string, params ...any) (row map[string]any, err error) {
	if err = c.makeTx(); err != nil {
		return nil, err
	}

	defer func(start time.Time) {
		c.log.Debug("QueryRow", slog.String("query", query), slog.Any("params", params), slog.Any("error", err), slog.Duration("queryduration", time.Since(start)))
	}(time.Now())

	result, err := c.tx.QueryContext(c.ctx, query, params...)
	if err != nil {
		return nil, fmt.Errorf("failed to execute query: %w", err)
	}
	defer func() { _ = result.Close() }()

	columns, err := result.Columns()
	if err != nil {
		return nil, err
	}

	if !result.Next() {
		if err := result.Err(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("query returned 0 rows, expected exactly 1 row")
	}

	n := len(columns)
	out := make([]any, n)
	for i := range out {
		out[i] = new(any)
	}
	if err := result.Scan(out...); err != nil {
		return nil, err
	}
	row = make(map[string]any, n)
	for i, col := range columns {
		row[col] = *out[i].(*any)
	}
	if result.Next() {
		return nil, fmt.Errorf("query returned more than 1 row, expected exactly 1 row")
	}
	if err := result.Err(); err != nil {
		return nil, err
	}
	return row, nil
}

// QueryVal executes a query, which must return one row with one column, and
// returns the value of the column.
func (c *DotSQL) QueryVal(query string, params ...any) (any, error) {
	row, err := c.QueryRow(query, params...)
	if err != nil {
		return nil, err
	}
	if len(row) != 1 {
		return nil, fmt.Errorf("query returned %d columns, expected 1", len(row))
	}
	for _, v := range row {
		return v, nil
	}
	panic("impossible condition")
}

// Commit manually commits any implicit transactions opened by this DotSQL. This
// is called automatically if there were no errors at the end of template
// execution.
func (c *DotSQL) Commit() (string, error) {
	return "", c.commit()
}

func (c *DotSQL) commit() error {
	c.closeOpenRows()
	if c.tx != nil {
		err := c.tx.Commit()
		c.log.Debug("commit", slog.Any("error", err))
		c.tx = nil
		return err
	}
	return nil
}

// Rollback manually rolls back any implicit transactions opened by this DotSql.
// This is called automatically if there were any errors that occurred during
// template execution.
func (c *DotSQL) Rollback() (string, error) {
	return "", c.rollback()
}

func (c *DotSQL) rollback() error {
	c.closeOpenRows()
	if c.tx != nil {
		err := c.tx.Rollback()
		c.log.Debug("rollback", slog.Any("error", err))
		c.tx = nil
		if errors.Is(err, sql.ErrTxDone) && c.ctx.Err() != nil {
			return nil
		}
		return err
	}
	return nil
}
