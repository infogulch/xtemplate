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
	xtemplate.RegisterPlugin("sql", func() xtemplate.Plugin { return &DotSQLConfig{} })
}

// WithSQL creates an [xtemplate.Option] that adds a SQL dot provider to the
// config. cfg is copied by value when WithSQL is called; each Instance / Reload
// build gets a fresh [DotSQLConfig]. When cfg.DB is set, the injected handle is
// shared intentionally and not closed on instance retire; otherwise Driver and
// ConnStr are opened on Init and closed on Close.
func WithSQL(cfg DotSQLConfig) xtemplate.Option {
	return func(c *xtemplate.Config) error {
		if cfg.DB == nil && (cfg.Driver == "" || cfg.ConnStr == "") {
			return fmt.Errorf("dotsql: plugin %q requires either DB or both Driver and ConnStr", cfg.Name)
		}
		return xtemplate.WithPlugin(func() xtemplate.Plugin {
			cp := cfg
			cp.closeOnce = nil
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
	if d.MaxOpenConns < 0 {
		return fmt.Errorf("dotsql: max_open_conns must be >= 0, got %d", d.MaxOpenConns)
	}
	if d.DB != nil {
		return nil
	}
	if d.Driver == "" || d.ConnStr == "" {
		return fmt.Errorf("dotsql: plugin %q requires both driver and connstr", d.Name)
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

var dotSQLPool = sync.Pool{
	New: func() any { return &DotSQL{} },
}

func (d *DotSQLConfig) Value(_ http.ResponseWriter, r *http.Request) (any, error) {
	ds := dotSQLPool.Get().(*DotSQL)
	ds.db = d.DB
	ds.ctx = r.Context()
	ds.opt = d.TxOptions
	ds.autocommit = xtemplate.IsFlushing(ds.ctx)
	return ds, nil
}
func (dp *DotSQLConfig) Finalize(v any, err error) error {
	d := v.(*DotSQL)
	if err != nil || xtemplate.ResponseStatus(d.ctx) >= 400 {
		err = errors.Join(err, d.rollback())
	} else {
		err = errors.Join(err, d.commit())
	}
	openRows := d.openRows[:0]
	if cap(openRows) > 8 {
		openRows = nil
	}
	*d = DotSQL{openRows: openRows}
	dotSQLPool.Put(d)
	return err
}
func (d *DotSQLConfig) Close() error {
	if d.closeOnce != nil {
		return d.closeOnce()
	}
	return nil
}

// DotSQL is used to create a dot field value that can query a SQL database. On
// buffered routes, calling any statement-executing method lazily opens a
// request transaction that commits automatically when template execution
// finishes without error and the buffered HTTP status is < 400, or rolls back
// automatically on template errors or HTTP statuses >= 400 (SetStatus,
// ReturnStatus, RespondWith). Call [DotSQL.Commit] explicitly first when a
// write should persist even on a 4xx/5xx response. On flushing/SSE routes
// ([xtemplate.IsFlushing]), statements execute directly in autocommit mode so
// long-lived streams see fresh committed data without holding a transaction
// open across events.
type DotSQL struct {
	db         *sql.DB
	ctx        context.Context
	opt        *sql.TxOptions
	tx         *sql.Tx
	autocommit bool
	openRows   []*sql.Rows
}

type sqlExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func (c *DotSQL) logQuery(log *slog.Logger, op, query string, paramCount int, start time.Time, err error) {
	log.LogAttrs(c.ctx, slog.LevelDebug, op,
		slog.String("query", query),
		slog.Int("param_count", paramCount),
		slog.Any("error", err),
		slog.Duration("queryduration", time.Since(start)),
	)
}

func (c *DotSQL) closeOpenRows() {
	for i, r := range c.openRows {
		_ = r.Close()
		c.openRows[i] = nil
	}
	c.openRows = c.openRows[:0]
}

func (c *DotSQL) removeOpenRows(target *sql.Rows) {
	for i, r := range c.openRows {
		if r == target {
			last := len(c.openRows) - 1
			c.openRows[i] = c.openRows[last]
			c.openRows[last] = nil
			c.openRows = c.openRows[:last]
			return
		}
	}
}

func (d *DotSQL) makeTx() (err error) {
	if d.tx == nil {
		d.tx, err = d.db.BeginTx(d.ctx, d.opt)
	}
	return
}

func (c *DotSQL) executor() (sqlExecutor, error) {
	if c.tx != nil {
		return c.tx, nil
	}
	if c.autocommit {
		return c.db, nil
	}
	if err := c.makeTx(); err != nil {
		return nil, err
	}
	return c.tx, nil
}

// Exec executes a statement with parameters and returns the raw [sql.Result].
// Note: this can be a bit difficult to use inside a template, consider using
// other methods that provide easier to use return values.
func (c *DotSQL) Exec(query string, params ...any) (result sql.Result, err error) {
	ex, err := c.executor()
	if err != nil {
		return
	}

	if log, ok := xtemplate.LoggerIf(c.ctx, slog.LevelDebug); ok {
		start := time.Now()
		defer func() { c.logQuery(log, "Exec", query, len(params), start, err) }()
	}

	return ex.ExecContext(c.ctx, query, params...)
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
	ex, err := c.executor()
	if err != nil {
		return nil, err
	}

	log, _ := xtemplate.LoggerIf(c.ctx, slog.LevelDebug)
	var start time.Time
	if log != nil {
		start = time.Now()
	}

	result, err := ex.QueryContext(c.ctx, query, params...)
	if err != nil {
		if log != nil {
			c.logQuery(log, "QueryRows", query, len(params), start, err)
		}
		return nil, fmt.Errorf("failed to execute query: %w", err)
	}

	columns, err := result.Columns()
	if err != nil {
		_ = result.Close()
		if log != nil {
			c.logQuery(log, "QueryRows", query, len(params), start, err)
		}
		return nil, err
	}

	c.openRows = append(c.openRows, result)

	return func(yield func(map[string]any) bool) {
		var err error
		defer func() {
			c.removeOpenRows(result)
			_ = result.Close()
			if log != nil {
				c.logQuery(log, "QueryRows", query, len(params), start, err)
			}
		}()

		n := len(columns)
		vals := make([]any, n)
		out := make([]any, n)
		for i := range out {
			out[i] = &vals[i]
		}

		for result.Next() {
			if err = result.Scan(out...); err != nil {
				panic(template.ExecError{Name: "QueryRows", Err: err})
			}
			row := make(map[string]any, n)
			for i, col := range columns {
				row[col] = vals[i]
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

func (c *DotSQL) querySingleRow(op, query string, params ...any) (columns []string, vals []any, err error) {
	ex, err := c.executor()
	if err != nil {
		return nil, nil, err
	}

	if log, ok := xtemplate.LoggerIf(c.ctx, slog.LevelDebug); ok {
		start := time.Now()
		defer func() { c.logQuery(log, op, query, len(params), start, err) }()
	}

	result, err := ex.QueryContext(c.ctx, query, params...)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to execute query: %w", err)
	}
	defer func() { _ = result.Close() }()

	columns, err = result.Columns()
	if err != nil {
		return nil, nil, err
	}

	if !result.Next() {
		if err := result.Err(); err != nil {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("query returned 0 rows, expected exactly 1 row")
	}

	n := len(columns)
	ptrs := make([]any, n)
	vals = make([]any, n)
	for i := range ptrs {
		ptrs[i] = &vals[i]
	}
	if err := result.Scan(ptrs...); err != nil {
		return nil, nil, err
	}
	if result.Next() {
		return nil, nil, fmt.Errorf("query returned more than 1 row, expected exactly 1 row")
	}
	if err := result.Err(); err != nil {
		return nil, nil, err
	}
	return columns, vals, nil
}

// QueryRow executes a query, which must return one row, and returns it as a
// map[string]any.
func (c *DotSQL) QueryRow(query string, params ...any) (row map[string]any, err error) {
	columns, vals, err := c.querySingleRow("QueryRow", query, params...)
	if err != nil {
		return nil, err
	}
	row = make(map[string]any, len(columns))
	for i, col := range columns {
		row[col] = vals[i]
	}
	return row, nil
}

// QueryVal executes a query, which must return one row with one column, and
// returns the value of the column.
func (c *DotSQL) QueryVal(query string, params ...any) (any, error) {
	columns, vals, err := c.querySingleRow("QueryVal", query, params...)
	if err != nil {
		return nil, err
	}
	if len(columns) != 1 {
		return nil, fmt.Errorf("query returned %d columns, expected 1", len(columns))
	}
	return vals[0], nil
}

// Commit manually commits any implicit transaction opened by this DotSQL.
// Uncommitted transactions otherwise commit automatically when template
// execution succeeds with HTTP status < 400.
func (c *DotSQL) Commit() (string, error) {
	return "", c.commit()
}

func (c *DotSQL) commit() error {
	c.closeOpenRows()
	if c.tx != nil {
		err := c.tx.Commit()
		if log, ok := xtemplate.LoggerIf(c.ctx, slog.LevelDebug); ok {
			log.LogAttrs(c.ctx, slog.LevelDebug, "commit", slog.Any("error", err))
		}
		c.tx = nil
		return err
	}
	return nil
}

// Rollback manually rolls back any implicit transaction opened by this DotSQL.
// Uncommitted transactions also roll back automatically on template errors or
// when the buffered HTTP response status is >= 400.
func (c *DotSQL) Rollback() (string, error) {
	return "", c.rollback()
}

func (c *DotSQL) rollback() error {
	c.closeOpenRows()
	if c.tx != nil {
		err := c.tx.Rollback()
		if log, ok := xtemplate.LoggerIf(c.ctx, slog.LevelDebug); ok {
			log.LogAttrs(c.ctx, slog.LevelDebug, "rollback", slog.Any("error", err))
		}
		c.tx = nil
		if errors.Is(err, sql.ErrTxDone) && c.ctx.Err() != nil {
			return nil
		}
		return err
	}
	return nil
}
