package ledger

import (
	"context"
	"database/sql/driver"
	"sync/atomic"

	"modernc.org/sqlite"
)

// SQLCounter counts driver executions, including prepared statements. A
// migration sent as a single batch counts once. SQL text is never collected.
type SQLCounter struct{ atomic.Uint64 }

type countedConnector struct {
	dsn     string
	counter *SQLCounter
}

type sqliteConn interface {
	driver.Conn
	driver.ExecerContext
	driver.QueryerContext
	driver.ConnPrepareContext
	driver.ConnBeginTx
}

type countedConn struct {
	sqliteConn
	counter *SQLCounter
}

type countedStmt struct {
	driver.Stmt
	counter *SQLCounter
}

func (c *countedConnector) Connect(_ context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &countedConn{conn.(sqliteConn), c.counter}, nil
}

func (c *countedConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.counter.Add(1)
	return c.sqliteConn.ExecContext(ctx, q, args)
}

func (c *countedConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.counter.Add(1)
	return c.sqliteConn.QueryContext(ctx, q, args)
}

func (c *countedConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	stmt, err := c.sqliteConn.PrepareContext(ctx, q)
	if err != nil {
		return nil, err
	}
	return &countedStmt{stmt, c.counter}, nil
}

func (s *countedStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	s.counter.Add(1)
	return s.Stmt.(driver.StmtExecContext).ExecContext(ctx, args)
}

func (s *countedStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	s.counter.Add(1)
	return s.Stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
}

func (c *countedConnector) Driver() driver.Driver { return &sqlite.Driver{} }
