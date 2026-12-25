-- Rebuilds used to keep only each user's top 2000 artists, 2000 albums and 3000 tracks, so long
-- tails were missing from Who Knows. Marking every index as last rebuilt long ago makes the
-- indexer rebuild them all, now in full, shortly after this deploys. They stay usable meanwhile:
-- 0 would mean "never indexed" and make commands wait for a first index.
UPDATE links SET indexed_at = 1 WHERE indexed_at > 0;
