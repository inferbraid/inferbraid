CREATE TABLE IF NOT EXISTS change_log (
  sequence_id BIGSERIAL PRIMARY KEY,
  namespace TEXT NOT NULL,
  kind TEXT NOT NULL,
  name TEXT NOT NULL,
  event_type VARCHAR(16) NOT NULL,
  created_at TIMESTAMPTZ NOT NULL
);
