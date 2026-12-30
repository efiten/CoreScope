-- Version 14: vacuum and analyze observations and transmissions after a change
-- of 2% of the rows, not 20% (vacuum) and 10% (analyze), PostgreSQL's defaults.
--
-- Retention replaces a fixed share of these tables a day, whatever their size:
-- 1/30 at retention.packetDays = 30. At 20% that is a vacuum every 6 days, and
-- until then the visibility map and the free space are that far behind. At 2%
-- it is one every 14 hours or so, and 2 days at 90 days of retention. The fixed
-- parts (50 rows, 1000 inserts) stay, so a small table is not vacuumed more.
--
-- SET of these parameters takes SHARE UPDATE EXCLUSIVE: reads and writes go on.
-- It waits for a manual VACUUM or ANALYZE of the table; a running autovacuum
-- gives way.
--
-- Never edit this file once shipped: add a new NNNN_name.sql instead.

ALTER TABLE observations SET (
	autovacuum_vacuum_scale_factor = 0.02,
	autovacuum_vacuum_insert_scale_factor = 0.02,
	autovacuum_analyze_scale_factor = 0.02);
ALTER TABLE transmissions SET (
	autovacuum_vacuum_scale_factor = 0.02,
	autovacuum_vacuum_insert_scale_factor = 0.02,
	autovacuum_analyze_scale_factor = 0.02);
