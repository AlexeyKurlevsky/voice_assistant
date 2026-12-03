DROP INDEX IF EXISTS idx_meetings_user_transcript_hash;
ALTER TABLE meetings DROP COLUMN IF EXISTS transcript_hash;
