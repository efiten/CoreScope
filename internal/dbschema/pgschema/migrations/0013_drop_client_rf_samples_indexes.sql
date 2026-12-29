-- Version 13: unused indexes on client_rf_samples: UNIQUE (rx_pubkey, sampled_at) has the same columns.
-- See version 9 for why each table has its own migration.
--
-- IF EXISTS: an operator may have dropped a repeated index by hand already.
--
-- Never edit this file once shipped: add a new NNNN_name.sql instead.

DROP INDEX IF EXISTS idx_crf_track;
