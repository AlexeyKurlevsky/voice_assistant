ALTER TABLE meetings ADD COLUMN transcript_hash TEXT;
CREATE UNIQUE INDEX idx_meetings_user_transcript_hash ON meetings (user_id, transcript_hash);
