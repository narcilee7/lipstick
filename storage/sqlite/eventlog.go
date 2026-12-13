package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/lipstick-dev/lipstick/protocol"
)

// EventLog is the durable, append-only session event log.
//
// Seq is assigned inside the insert transaction from the session's current max,
// so two concurrent appends cannot produce the same sequence number. Ephemeral
// events are not persisted and get seq 0, matching the port contract.
type EventLog struct {
	db *sql.DB
}

// Append implements storage.EventLog.
func (l *EventLog) Append(ctx context.Context, sessionID string, ev protocol.Event) (int64, error) {
	if !ev.Type.Durable() {
		return 0, nil
	}
	payload, err := protocol.MarshalPayload(ev.Payload)
	if err != nil {
		return 0, err
	}

	// Sequence allocation and insert are one statement, so two concurrent
	// appends cannot read the same MAX(seq) (ADR-0007). A separate
	// SELECT-then-INSERT would need an explicit transaction to be correct.
	var seq int64
	row := l.db.QueryRowContext(ctx, `
INSERT INTO events(session_id, seq, run_id, turn_id, step, caused_by, type, payload, raw)
VALUES (?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM events WHERE session_id = ?), ?, ?, ?, ?, ?, ?, ?)
RETURNING seq`,
		sessionID, sessionID, ev.RunID, ev.TurnID, ev.Step, ev.CausedBy, string(ev.Type), []byte(payload), []byte(ev.Raw))
	if err := row.Scan(&seq); err != nil {
		return 0, fmt.Errorf("sqlite: append event: %w", err)
	}
	return seq, nil
}

// Read implements storage.EventLog.
func (l *EventLog) Read(ctx context.Context, sessionID string, from int64, limit int) ([]protocol.Event, error) {
	query := `SELECT seq, run_id, turn_id, step, caused_by, type, payload, raw FROM events WHERE session_id = ? AND seq > ? ORDER BY seq`
	args := []any{sessionID, from}
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := l.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: read events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []protocol.Event
	for rows.Next() {
		var (
			seq      int64
			runID    string
			turnID   string
			step     int
			causedBy string
			evType   string
			payload  []byte
			raw      []byte
		)
		if err := rows.Scan(&seq, &runID, &turnID, &step, &causedBy, &evType, &payload, &raw); err != nil {
			return nil, fmt.Errorf("sqlite: scan event: %w", err)
		}
		ev := protocol.Event{
			Seq:       &seq,
			SessionID: sessionID,
			RunID:     runID,
			TurnID:    turnID,
			Step:      step,
			CausedBy:  causedBy,
			Type:      protocol.EventType(evType),
			Raw:       json.RawMessage(raw),
		}
		// Decoding failures are reported, not fatal: the caller sees the
		// event with Raw intact and decides.
		typed, derr := protocol.UnmarshalPayload(ev.Type, json.RawMessage(payload))
		if derr != nil {
			return nil, derr
		}
		ev.Payload = typed
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: iterate events: %w", err)
	}
	return out, nil
}

// Latest implements storage.EventLog.
// DeleteSession implements storage.EventLog. Deleting the rows is enough for
// the sequence to restart: the next append derives it from MAX(seq) over what
// remains.
func (l *EventLog) DeleteSession(ctx context.Context, sessionID string) (int, error) {
	res, err := l.db.ExecContext(ctx, `DELETE FROM events WHERE session_id = ?`, sessionID)
	if err != nil {
		return 0, fmt.Errorf("sqlite: delete session events: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("sqlite: delete session events: %w", err)
	}
	return int(n), nil
}

func (l *EventLog) Latest(ctx context.Context, sessionID string) (int64, error) {
	var latest sql.NullInt64
	row := l.db.QueryRowContext(ctx, `SELECT MAX(seq) FROM events WHERE session_id = ?`, sessionID)
	if err := row.Scan(&latest); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, fmt.Errorf("sqlite: latest seq: %w", err)
	}
	return latest.Int64, nil
}
