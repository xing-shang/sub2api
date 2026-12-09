//go:build integration

package requestlog

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestRequestContentPostgresAtomicPersistenceAndIndex(t *testing.T) {
	dsn := os.Getenv("REQUEST_CONTENT_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	schema, err := os.ReadFile(filepath.Join("..", "..", "migrations", "253_request_content_recording.sql"))
	require.NoError(t, err)
	_, err = db.Exec(string(schema))
	require.NoError(t, err)
	store := NewSQLStore(db)
	r := NewRecorder(store, nil, newTestCrypt(t), filepath.Join(t.TempDir(), "journal"))
	require.NoError(t, r.UpdateSettings(context.Background(), Settings{Enabled: true}))
	record := completeRecord()
	record.Platform = "deepseek"
	record.APIKeyID = 71
	record.AccountID = 101
	c := r.Begin(record)
	c.Input([]byte(`{"input":"synthetic private prompt","api_key":"test-secret"}`))
	c.Output([]byte(`{"output":"synthetic private response"}`))
	c.Finish(record)
	r.RunOnce(context.Background())
	got, err := store.Get(context.Background(), c.ID())
	require.NoError(t, err)
	require.Equal(t, "saved", got.CaptureState)
	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM request_content_chunks WHERE log_id=$1`, c.ID()).Scan(&count))
	require.Equal(t, 2, count)
	var encrypted string
	require.NoError(t, db.QueryRow(`SELECT data FROM request_content_chunks WHERE log_id=$1 AND direction='input'`, c.ID()).Scan(&encrypted))
	require.NotContains(t, encrypted, "synthetic private prompt")
	require.NotContains(t, encrypted, "test-secret")
	var metadata string
	require.NoError(t, db.QueryRow(`SELECT metadata::text FROM request_content_logs WHERE id=$1`, c.ID()).Scan(&metadata))
	require.NotContains(t, metadata, "synthetic private prompt")
	require.NoError(t, store.Link(context.Background(), c.ID(), "forced:usage:101"))
	require.NoError(t, store.Link(context.Background(), c.ID(), "forced:usage:101"))
	listed, err := store.List(context.Background(), Filter{RequestID: "forced:usage:101", Platform: "deepseek", APIKeyID: 71, Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.Equal(t, int64(1), listed.Total)
	require.Len(t, listed.Items[0].BillingRequestIDs, 1)
	broken := *got
	broken.Model = "must-not-commit"
	err = store.Save(context.Background(), broken, func(emit func(Chunk) error) error {
		if err := emit(Chunk{Direction: "input", Seq: 0, Data: "not committed"}); err != nil {
			return err
		}
		return errors.New("simulated failure")
	})
	require.Error(t, err)
	unchanged, err := store.Get(context.Background(), c.ID())
	require.NoError(t, err)
	require.NotEqual(t, "must-not-commit", unchanged.Model)
	var body bytes.Buffer
	require.NoError(t, r.ReadBody(context.Background(), c.ID(), "input", &body))
	require.Contains(t, body.String(), "synthetic private prompt")
	require.NotContains(t, body.String(), "test-secret")
	_, err = db.Exec(`DROP TABLE request_content_chunks,request_content_logs`)
	require.NoError(t, err)
}
