-- Index jobs that fail back off instead of being picked first on every pass: the indexer takes
-- the links due with the oldest rebuild or update, so a few that always fail used to starve every
-- other link. retry_at is when a failed link may be tried again (Unix seconds, 0 = any time).
ALTER TABLE links ADD COLUMN index_failures integer NOT NULL DEFAULT 0;
ALTER TABLE links ADD COLUMN retry_at bigint NOT NULL DEFAULT 0;
