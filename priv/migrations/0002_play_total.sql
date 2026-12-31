-- How many plays femme reported when the index was last rebuilt, plus those counted since. When
-- femme reports more (plays synced or imported with past dates, which updates cannot see) or fewer
-- (deleted plays), the index is rebuilt. Existing links start at 0, so they rebuild once.
ALTER TABLE links ADD COLUMN play_total bigint NOT NULL DEFAULT 0;
