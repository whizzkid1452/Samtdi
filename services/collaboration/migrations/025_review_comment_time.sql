ALTER TABLE review_comments
    ADD COLUMN position_ms bigint CHECK (position_ms >= 0);
