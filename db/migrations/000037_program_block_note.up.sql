-- Fail fast instead of queueing behind a long transaction and stalling every query after it.
-- If this migration fails, the whole transaction rolls back and golang-migrate marks version 37
-- dirty. Recovery: `migrate force 36`, fix the cause, redeploy.
SET LOCAL lock_timeout = '3s';

-- Take both table locks first, in one statement: the two ALTER sets below would otherwise
-- lock the tables one after the other and could deadlock with a writer taking them the other
-- way round.
LOCK TABLE mentorix.program_week_day_blocks, mentorix.program_version_week_day_blocks IN ACCESS EXCLUSIVE MODE;

-- A note is a block with free text and no exercises. The old code never writes the new type, so
-- it keeps serving during a deploy, and no note exists until the new code is live. Rolling the
-- code back after notes exist is not supported: roll forward only. The down refuses while notes
-- exist.

ALTER TABLE mentorix.program_week_day_blocks
  DROP CONSTRAINT program_week_day_blocks_block_type_check;

ALTER TABLE mentorix.program_week_day_blocks
  ADD CONSTRAINT program_week_day_blocks_block_type_check CHECK (
    block_type IN (
      'single', 'emom', 'amrap', 'for_time', 'intervals',
      'chipper', 'superset',
      'skill_work', 'strength', 'conditioning', 'gymnastics', 'weightlifting',
      'note'
    )
  );

ALTER TABLE mentorix.program_version_week_day_blocks
  DROP CONSTRAINT program_version_week_day_blocks_block_type_check;

ALTER TABLE mentorix.program_version_week_day_blocks
  ADD CONSTRAINT program_version_week_day_blocks_block_type_check CHECK (
    block_type IN (
      'single', 'emom', 'amrap', 'for_time', 'intervals',
      'chipper', 'superset',
      'skill_work', 'strength', 'conditioning', 'gymnastics', 'weightlifting',
      'note'
    )
  );

-- A note keeps its text between 1 and 1000 characters once spaces, tabs and line breaks are
-- trimmed. Other types are not constrained. No note exists before this migration, so the constraint validates at once.
ALTER TABLE mentorix.program_week_day_blocks
  ADD CONSTRAINT program_week_day_blocks_note_instruction_check CHECK (
    block_type <> 'note' OR char_length(btrim(instruction, E' \t\r\n')) BETWEEN 1 AND 1000
  );

ALTER TABLE mentorix.program_version_week_day_blocks
  ADD CONSTRAINT program_version_week_day_blocks_note_instruction_check CHECK (
    block_type <> 'note' OR char_length(btrim(instruction, E' \t\r\n')) BETWEEN 1 AND 1000
  );
