-- Refuse rollback while project documents exist; move them to private first.
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM doc WHERE visibility = 'project') OR EXISTS (SELECT 1 FROM doc_folder WHERE visibility = 'project') THEN
  RAISE EXCEPTION 'move project docs and folders to private before rollback';
 END IF;
END $$;
ALTER TABLE doc DROP COLUMN IF EXISTS project_id;
ALTER TABLE doc_folder DROP COLUMN IF EXISTS project_id;
