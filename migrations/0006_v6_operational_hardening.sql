-- spec.md v6 §5
CREATE TABLE face_registered_kiosks (
    device_id     VARCHAR(128) PRIMARY KEY,
    location_name VARCHAR(100) NOT NULL,
    is_active     BOOLEAN NOT NULL DEFAULT TRUE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE face_profiles
    ADD COLUMN requires_post_audit BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN post_audited_by     UUID NULL REFERENCES employees(id),
    ADD COLUMN post_audited_at     TIMESTAMPTZ NULL;

ALTER TABLE face_verification_logs
    ADD COLUMN device_id                  VARCHAR(128) NULL,
    ADD COLUMN multi_account_device_alert BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN challenge_created_at       TIMESTAMPTZ NULL,
    ADD COLUMN glare_ratio                REAL NULL,
    ADD COLUMN landmark_shift_px          REAL NULL,
    ADD COLUMN mad_face                   REAL NULL,
    ADD COLUMN face_iou                   REAL NULL,
    ADD COLUMN iod_px                     REAL NULL,
    ADD COLUMN frame_gap_ms               INTEGER NULL,
    ADD COLUMN luma_mean                  REAL NULL,
    ADD COLUMN luma_std                   REAL NULL,
    ADD COLUMN lr_asymmetry               REAL NULL,
    ADD COLUMN client_user_agent          TEXT NULL;

CREATE INDEX idx_face_logs_device_daily
    ON face_verification_logs (device_id, created_at DESC)
    WHERE device_id IS NOT NULL;
