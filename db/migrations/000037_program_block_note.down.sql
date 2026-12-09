SET LOCAL lock_timeout = '3s';

-- Fails closed: a note has no equivalent in the 12-value block type list, and turning it into
-- another type would invent a training block or drop the trainer's text. Remove the notes in
-- both trees first, then run the down again.
-- Completion snapshots (client_workout_completions.day_snapshot) may hold note blocks and are
-- left as they are on purpose: they are frozen history, passed through as raw JSON and never
-- decoded by block type in the backend.
-- A refusal or a lock timeout rolls the statement back but leaves golang-migrate marking the
-- database dirty at version 36 while the schema is still at 37. Recovery: `migrate force 37`,
-- then run the down again.
-- ACCESS EXCLUSIVE up front: the ALTERs below need it, so taking it now avoids a lock upgrade
-- (and a deadlock window) halfway through.
LOCK TABLE
  mentorix.program_week_day_blocks,
  mentorix.program_version_week_day_blocks
IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM mentorix.program_week_day_blocks WHERE block_type = 'note')
     OR EXISTS (SELECT 1 FROM mentorix.program_version_week_day_blocks WHERE block_type = 'note') THEN
    RAISE EXCEPTION 'cannot migrate down: note blocks exist; delete them first';
  END IF;
END
$$;

ALTER TABLE mentorix.program_version_week_day_blocks
  DROP CONSTRAINT program_version_week_day_blocks_note_instruction_check;

ALTER TABLE mentorix.program_week_day_blocks
  DROP CONSTRAINT program_week_day_blocks_note_instruction_check;

ALTER TABLE mentorix.program_week_day_blocks
  DROP CONSTRAINT program_week_day_blocks_block_type_check;

ALTER TABLE mentorix.program_week_day_blocks
  ADD CONSTRAINT program_week_day_blocks_block_type_check CHECK (
    block_type IN (
      'single', 'emom', 'amrap', 'for_time', 'intervals',
      'chipper', 'superset',
      'skill_work', 'strength', 'conditioning', 'gymnastics', 'weightlifting'
    )
  );

ALTER TABLE mentorix.program_version_week_day_blocks
  DROP CONSTRAINT program_version_week_day_blocks_block_type_check;

ALTER TABLE mentorix.program_version_week_day_blocks
  ADD CONSTRAINT program_version_week_day_blocks_block_type_check CHECK (
    block_type IN (
      'single', 'emom', 'amrap', 'for_time', 'intervals',
      'chipper', 'superset',
      'skill_work', 'strength', 'conditioning', 'gymnastics', 'weightlifting'
    )
  );
