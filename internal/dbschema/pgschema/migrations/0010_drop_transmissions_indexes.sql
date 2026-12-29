-- Version 10: unused indexes on transmissions: the two channel indexes that version 9 replaces, and the
-- one on hash, which has a UNIQUE constraint.
-- See version 9 for why each table has its own migration.
--
-- IF EXISTS: an operator may have dropped a repeated index by hand already.
--
-- Never edit this file once shipped: add a new NNNN_name.sql instead.

DROP INDEX IF EXISTS idx_transmissions_channel_hash_payload;
DROP INDEX IF EXISTS idx_tx_channel_hash;
DROP INDEX IF EXISTS idx_transmissions_hash;
