ALTER TABLE messages DROP COLUMN IF EXISTS attendance_header, DROP COLUMN IF EXISTS attendance_name;
DROP TABLE IF EXISTS attendance_names;
DROP TABLE IF EXISTS attendance_header_settings;
