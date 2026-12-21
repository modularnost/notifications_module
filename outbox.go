package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	_ "modernc.org/sqlite"
)

type checkpoint struct {
	cursor       int64
	initial, gap bool
}
type eventPage struct {
	Items  []Event `json:"items"`
	Cursor int64   `json:"cursor"`
}

func openOutbox(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
 CREATE TABLE IF NOT EXISTS checkpoint(
 singleton INTEGER PRIMARY KEY CHECK(singleton=1),
 cursor INTEGER NOT NULL, initial INTEGER NOT NULL, gap INTEGER NOT NULL);
 INSERT OR IGNORE INTO checkpoint VALUES(1,-1,1,0);
 CREATE TABLE IF NOT EXISTS outbox(
 event_id INTEGER NOT NULL, rule_id TEXT NOT NULL, destination_id TEXT NOT NULL,
 event BLOB NOT NULL, PRIMARY KEY(event_id,rule_id,destination_id));`)
	if err == nil {
		err = migrateDelivery(db)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func position(ctx context.Context, db *sql.DB) (checkpoint, error) {
	var p checkpoint
	err := db.QueryRowContext(ctx, "SELECT cursor,initial,gap FROM checkpoint").Scan(&p.cursor, &p.initial, &p.gap)
	return p, err
}

func commitPage(ctx context.Context, db *sql.DB, p checkpoint, page eventPage, cfg Settings) error {
	if page.Cursor < 0 || page.Cursor < p.cursor || page.Items == nil || len(page.Items) > 64 {
		return errors.New("invalid event page")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	last := p.cursor
	for _, e := range page.Items {
		if e.ID <= 0 || e.ID <= last || e.ID > page.Cursor || e.Source == "" || e.Type == "" || e.SchemaVersion < 1 || e.Data == nil {
			return errors.New("invalid event")
		}
		last = e.ID
		if p.initial {
			continue
		}
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		for _, r := range cfg.matchingRules(e) {
			for _, dest := range r.Destinations {
				_, err = tx.ExecContext(ctx, `INSERT INTO outbox(event_id,rule_id,destination_id,event) VALUES(?,?,?,?)
 ON CONFLICT(event_id,rule_id,destination_id) DO NOTHING`, e.ID, r.ID, dest, data)
				if err != nil {
					return err
				}
			}
		}
	}
	// The panel returns at most 64 items. Drain full pages before going live.
	if _, err = tx.ExecContext(ctx, "UPDATE checkpoint SET cursor=?, initial=?", page.Cursor, p.initial && len(page.Items) == 64); err != nil {
		return err
	}
	return tx.Commit()
}
