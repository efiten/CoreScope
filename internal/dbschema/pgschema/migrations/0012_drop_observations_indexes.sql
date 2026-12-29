-- Version 12: unused indexes on observations: each is the first column of a composite index
-- (idx_observations_tx_ts, idx_observations_observer_idx_timestamp).
-- See version 9 for why each table has its own migration.
--
-- IF EXISTS: an operator may have dropped a repeated index by hand already.
--
-- Never edit this file once shipped: add a new NNNN_name.sql instead.

DROP INDEX IF EXISTS idx_observations_transmission_id;
DROP INDEX IF EXISTS idx_observations_observer_idx;
