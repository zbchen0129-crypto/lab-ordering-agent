CREATE SCHEMA IF NOT EXISTS mock_lis;
CREATE TABLE IF NOT EXISTS mock_lis.orders (
    id TEXT PRIMARY KEY,
    patient_id TEXT NOT NULL CHECK (length(patient_id) BETWEEN 1 AND 128),
    items TEXT[] NOT NULL CHECK (cardinality(items) BETWEEN 1 AND 50),
    received_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
