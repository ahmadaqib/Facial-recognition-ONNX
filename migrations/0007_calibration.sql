-- Calibration support (prd.md §6.1): manual labels, log-only decisions, latency, CSV export view.
ALTER TABLE face_verification_logs
    ADD COLUMN label             VARCHAR(10) NULL CHECK (label IN ('genuine', 'spoof')),
    ADD COLUMN would_reject_code VARCHAR(40) NULL,
    ADD COLUMN processing_ms     INTEGER NULL;

CREATE VIEW calibration_export AS
SELECT l.id, l.employee_id, l.purpose, l.status, l.error_code, l.would_reject_code, l.label,
       l.liveness_score, l.similarity_score, l.blur_score, l.mad_face, l.landmark_shift_px, l.iod_px,
       l.face_iou, l.frame_gap_ms, l.luma_mean, l.luma_std, l.glare_ratio, l.lr_asymmetry,
       l.processing_ms, l.device_id, l.client_user_agent, l.created_at, l.embedding
FROM face_verification_logs l
WHERE l.label IS NOT NULL;
