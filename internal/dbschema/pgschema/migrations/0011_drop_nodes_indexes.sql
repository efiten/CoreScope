-- Version 11: unused indexes on nodes: idx_nodes_newest of version 9 replaces it.
-- See version 9 for why each table has its own migration.
--
-- IF EXISTS: an operator may have dropped a repeated index by hand already.
--
-- Never edit this file once shipped: add a new NNNN_name.sql instead.

DROP INDEX IF EXISTS idx_nodes_last_seen;
