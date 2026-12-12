-- alerts.Insert reads the latest detected_at on every insert; the other index leads with user_id.

-- +goose Up
CREATE INDEX alerts_by_detected_at ON alerts (detected_at);

-- +goose Down
DROP INDEX alerts_by_detected_at;
