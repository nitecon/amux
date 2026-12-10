package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/eventbus"
	"modernc.org/sqlite"
)

type closeGateDriver struct {
	delegate                                         driver.Driver
	rollbackStarted, allowRollback, connectionClosed chan struct{}
	closeOnce                                        sync.Once
}
type closeGateConn struct {
	driver.Conn
	gate *closeGateDriver
}
type closeGateTx struct {
	driver.Tx
	gate *closeGateDriver
}

func (d *closeGateDriver) Open(name string) (driver.Conn, error) {
	c, err := d.delegate.Open(name)
	if err != nil {
		return nil, err
	}
	return &closeGateConn{Conn: c, gate: d}, nil
}
func (c *closeGateConn) Begin() (driver.Tx, error) {
	tx, err := c.Conn.Begin()
	if err != nil {
		return nil, err
	}
	return &closeGateTx{Tx: tx, gate: c.gate}, nil
}
func (c *closeGateConn) Close() error {
	err := c.Conn.Close()
	c.gate.closeOnce.Do(func() { close(c.gate.connectionClosed) })
	return err
}
func (tx *closeGateTx) Rollback() error {
	close(tx.gate.rollbackStarted)
	<-tx.gate.allowRollback
	return tx.Tx.Rollback()
}

func TestStoreCloseWaitsForCanceledTransactionRollback(t *testing.T) {
	gate := &closeGateDriver{delegate: &sqlite.Driver{}, rollbackStarted: make(chan struct{}), allowRollback: make(chan struct{}), connectionClosed: make(chan struct{})}
	name := "close-gate-" + uuid.NewString()
	sql.Register(name, gate)
	db, err := sql.Open(name, filepath.Join(t.TempDir(), "fixture.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if _, err := db.Exec("CREATE TABLE example(value TEXT)"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO example VALUES ('fixture')"); err != nil {
		t.Fatal(err)
	}
	var release sync.Once
	unblock := func() { release.Do(func() { close(gate.allowRollback) }) }
	defer unblock()
	cancel()
	select {
	case <-gate.rollbackStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("asynchronous rollback did not start")
	}
	if err := tx.Rollback(); !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("concurrent rollback: %v", err)
	}
	store := &Store{db: db, bus: eventbus.New()}
	closed := make(chan error, 2)
	go func() { closed <- store.Close() }()
	go func() { closed <- store.Close() }()
	select {
	case err := <-closed:
		t.Fatalf("Close returned before rollback finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	unblock()
	for range 2 {
		select {
		case err := <-closed:
			if err != nil {
				t.Fatalf("close: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Close did not finish")
		}
	}
	select {
	case <-gate.connectionClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("SQLite connection remained open")
	}
	if err := store.Close(); err != nil {
		t.Fatalf("repeated close: %v", err)
	}
}
