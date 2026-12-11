-- Base schema [v5] as assumed by spec.md v6 §5 (reconstructed; verify against the original v5 doc).
CREATE TABLE employees (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name       VARCHAR(100) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE face_profiles (
    employee_id UUID PRIMARY KEY REFERENCES employees(id) ON DELETE CASCADE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE face_templates (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    employee_id UUID NOT NULL REFERENCES employees(id) ON DELETE CASCADE,
    slot        VARCHAR(20) NOT NULL CHECK (slot IN ('ANCHOR', 'ADAPTIVE_ROLLING')),
    embedding   REAL[] NOT NULL CHECK (array_length(embedding, 1) = 128),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_face_templates_employee ON face_templates(employee_id);
CREATE UNIQUE INDEX uq_face_templates_rolling ON face_templates(employee_id) WHERE slot = 'ADAPTIVE_ROLLING';

CREATE TABLE face_challenges (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    employee_id UUID NOT NULL REFERENCES employees(id) ON DELETE CASCADE,
    purpose     VARCHAR(10) NOT NULL CHECK (purpose IN ('ENROLL', 'CHECK_IN', 'CHECK_OUT')),
    lat         DOUBLE PRECISION NULL,
    lng         DOUBLE PRECISION NULL,
    accuracy_m  REAL NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at  TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ NULL
);

CREATE TABLE face_verification_logs (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    employee_id      UUID NOT NULL REFERENCES employees(id) ON DELETE CASCADE,
    challenge_id     UUID NOT NULL REFERENCES face_challenges(id) ON DELETE CASCADE,
    idempotency_key  VARCHAR(128) NOT NULL,
    purpose          VARCHAR(10) NOT NULL,
    status           VARCHAR(10) NOT NULL CHECK (status IN ('VERIFIED', 'ENROLLED', 'REJECTED')),
    error_code       VARCHAR(40) NULL,
    response_status  INTEGER NOT NULL,
    response_body    JSONB NOT NULL,
    liveness_score   REAL NULL,
    similarity_score REAL NULL,
    blur_score       REAL NULL,
    embedding        REAL[] NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (employee_id, idempotency_key)
);
CREATE INDEX idx_face_logs_verified ON face_verification_logs(employee_id, created_at DESC) WHERE status = 'VERIFIED';
