package requestlog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type SQLStore struct{ db *sql.DB }

func NewSQLStore(db *sql.DB) *SQLStore { return &SQLStore{db: db} }

func (s *SQLStore) Save(ctx context.Context, record Record, source ChunkSource) error {
	meta, err := json.Marshal(record)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO request_content_logs
		(id, created_at, request_id, parent_id, user_id, api_key_id, account_id, platform, model, outcome, capture_state, metadata)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb)
		ON CONFLICT (id) DO UPDATE SET request_id=EXCLUDED.request_id, user_id=EXCLUDED.user_id,
		api_key_id=EXCLUDED.api_key_id, account_id=EXCLUDED.account_id, platform=EXCLUDED.platform,
		model=EXCLUDED.model, outcome=EXCLUDED.outcome, capture_state=EXCLUDED.capture_state,
		metadata=CASE WHEN request_content_logs.metadata ? 'billing_request_ids'
		THEN EXCLUDED.metadata || jsonb_build_object('billing_request_ids',request_content_logs.metadata->'billing_request_ids')
		ELSE EXCLUDED.metadata END`,
		record.ID, record.CreatedAt, record.RequestID, record.ParentID, record.UserID, record.APIKeyID,
		record.AccountID, record.Platform, record.Model, record.Outcome, record.CaptureState, string(meta))
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM request_content_chunks WHERE log_id=$1`, record.ID); err != nil {
		return err
	}
	if err = source(func(chunk Chunk) error {
		_, writeErr := tx.ExecContext(ctx, `INSERT INTO request_content_chunks(log_id,direction,seq,data) VALUES($1,$2,$3,$4)`,
			record.ID, chunk.Direction, chunk.Seq, chunk.Data)
		return writeErr
	}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLStore) List(ctx context.Context, f Filter) (*List, error) {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize < 1 || f.PageSize > 100 {
		f.PageSize = 20
	}
	where := []string{"TRUE"}
	args := []any{}
	add := func(clause string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf(clause, len(args)))
	}
	if f.RequestID != "" {
		args = append(args, f.RequestID)
		where = append(where, fmt.Sprintf("(request_id=$%d OR COALESCE(metadata->'billing_request_ids','[]'::jsonb) ? $%d)", len(args), len(args)))
	}
	if f.Platform != "" {
		add("platform=$%d", f.Platform)
	}
	if f.Model != "" {
		add("model=$%d", f.Model)
	}
	if f.Outcome != "" {
		add("outcome=$%d", f.Outcome)
	}
	if f.APIKeyID > 0 {
		add("api_key_id=$%d", f.APIKeyID)
	}
	if f.AccountID > 0 {
		add("account_id=$%d", f.AccountID)
	}
	if f.Start != nil {
		add("created_at >= $%d", *f.Start)
	}
	if f.End != nil {
		add("created_at < $%d", *f.End)
	}
	clause := strings.Join(where, " AND ")
	result := &List{Items: []Record{}, Page: f.Page, PageSize: f.PageSize}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM request_content_logs WHERE `+clause, args...).Scan(&result.Total); err != nil {
		return nil, err
	}
	query := `SELECT metadata FROM request_content_logs WHERE ` + clause + fmt.Sprintf(` ORDER BY created_at DESC,id DESC LIMIT $%d OFFSET $%d`, len(args)+1, len(args)+2)
	args = append(args, f.PageSize, (f.Page-1)*f.PageSize)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var record Record
		if err := json.Unmarshal(raw, &record); err != nil {
			return nil, err
		}
		result.Items = append(result.Items, record)
	}
	return result, rows.Err()
}

func (s *SQLStore) Get(ctx context.Context, id string) (*Record, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT metadata FROM request_content_logs WHERE id=$1`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var result Record
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *SQLStore) ReadChunks(ctx context.Context, id, direction string, emit func(Chunk) error) error {
	rows, err := s.db.QueryContext(ctx, `SELECT seq,data FROM request_content_chunks WHERE log_id=$1 AND direction=$2 ORDER BY seq`, id, direction)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		chunk := Chunk{Direction: direction}
		if err := rows.Scan(&chunk.Seq, &chunk.Data); err != nil {
			return err
		}
		if err := emit(chunk); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (s *SQLStore) DeleteBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM request_content_logs WHERE id IN
		(SELECT id FROM request_content_logs WHERE created_at<$1 ORDER BY created_at LIMIT 1000)`, cutoff)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (s *SQLStore) Link(ctx context.Context, id, requestID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE request_content_logs SET metadata=jsonb_set(metadata,'{billing_request_ids}',
		CASE WHEN COALESCE(metadata->'billing_request_ids','[]'::jsonb) ? $2 THEN COALESCE(metadata->'billing_request_ids','[]'::jsonb)
		ELSE COALESCE(metadata->'billing_request_ids','[]'::jsonb) || jsonb_build_array($2::text) END) WHERE id=$1`, id, requestID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}
