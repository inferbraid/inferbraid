CREATE TABLE IF NOT EXISTS change_log (
  sequence_id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  namespace VARCHAR(255) NOT NULL,
  kind VARCHAR(255) NOT NULL,
  name VARCHAR(255) NOT NULL,
  event_type VARCHAR(16) NOT NULL,
  created_at DATETIME(6) NOT NULL,
  INDEX change_log_partition_sequence_idx(namespace, kind, sequence_id)
) ENGINE=InnoDB;
