SET LOCAL lock_timeout = '3s';

-- Deploy the previous code first: the current one reads the tables with every program.
-- Drops every leaderboard and result.
DROP VIEW IF EXISTS mentorix.program_block_leaderboard_participants;
DROP TABLE IF EXISTS mentorix.program_block_leaderboard_results;
DROP TABLE IF EXISTS mentorix.program_block_leaderboards;
