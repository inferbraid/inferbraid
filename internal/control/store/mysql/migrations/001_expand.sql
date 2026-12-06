CREATE TABLE IF NOT EXISTS objects (
  namespace VARCHAR(255) NOT NULL,
  kind VARCHAR(255) NOT NULL,
  name VARCHAR(255) NOT NULL,
  revision VARCHAR(255) NOT NULL,
  payload LONGBLOB NOT NULL,
  updated_at DATETIME(6) NOT NULL,
  PRIMARY KEY(namespace, kind, name)
) ENGINE=InnoDB;
