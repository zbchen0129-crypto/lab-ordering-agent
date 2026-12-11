CREATE TABLE IF NOT EXISTS panels (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    input_text TEXT NOT NULL,
    patient_id TEXT,
    draw_date DATE,
    extraction JSONB,
    state TEXT NOT NULL DEFAULT 'received'
        CHECK (state IN ('received', 'extracted', 'review', 'rejected', 'pending_lis', 'ordered')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE IF NOT EXISTS orders (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    panel_id UUID NOT NULL UNIQUE REFERENCES panels(id),
    patient_id TEXT NOT NULL,
    draw_date DATE NOT NULL,
    items TEXT[] NOT NULL CHECK (cardinality(items) > 0),
    state TEXT NOT NULL DEFAULT 'pending_lis' CHECK (state IN ('pending_lis', 'ordered')),
    lis_receipt JSONB,
    delivery_attempts INTEGER NOT NULL DEFAULT 0,
    next_delivery_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX IF NOT EXISTS orders_pending_due ON orders (next_delivery_at)
    WHERE state = 'pending_lis';
CREATE INDEX IF NOT EXISTS orders_patient_draw ON orders (patient_id, draw_date);

CREATE TABLE IF NOT EXISTS reviews (
    panel_id UUID PRIMARY KEY REFERENCES panels(id),
    state TEXT NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'approved', 'rejected', 'modified')),
    reviewer TEXT,
    reason TEXT,
    revised_extraction JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    completed_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS audit_events (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    panel_id UUID NOT NULL REFERENCES panels(id),
    actor TEXT NOT NULL,
    kind TEXT NOT NULL,
    details JSONB NOT NULL,
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX IF NOT EXISTS audit_events_panel ON audit_events (panel_id, id);

ALTER TABLE panels ADD COLUMN IF NOT EXISTS decision JSONB;
