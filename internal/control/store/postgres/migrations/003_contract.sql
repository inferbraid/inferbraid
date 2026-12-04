CREATE INDEX IF NOT EXISTS change_log_partition_sequence_idx
  ON change_log(namespace, kind, sequence_id);
