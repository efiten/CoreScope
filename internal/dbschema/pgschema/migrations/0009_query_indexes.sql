-- Version 9: the indexes the node and channel pages read in order. The SQLite
-- form is dbschema.QueryIndexStatements and ReplacedIndexStatements, plus the
-- drops in dbschema.Apply.
--
-- The builds let readers through. Versions 10 to 13 drop the indexes that these
-- replace and those that repeat another one, one table each: a drop locks its
-- table against readers until the end of the transaction, and a transaction
-- that locks a second table while a query holds that one and waits for the
-- first is a deadlock.
--
-- Never edit this file once shipped: add a new NNNN_name.sql instead.

CREATE INDEX idx_tx_channel_last_seen ON transmissions(channel_hash, last_seen DESC, id DESC) WHERE payload_type = 5;
CREATE INDEX idx_tx_channel_first_seen ON transmissions(channel_hash, first_seen) WHERE payload_type = 5;
CREATE INDEX idx_tx_advert_pubkey_seen ON transmissions(from_pubkey, first_seen, id) WHERE payload_type = 4;
CREATE INDEX idx_nodes_newest ON nodes(last_seen DESC NULLS LAST, public_key);

-- The ingestor schedules the SQLite form under this name; a copy of this
-- database to SQLite is created with the indexes.
INSERT INTO _async_migrations (name, status, ended_at) VALUES
	('query_indexes_v1', 'done', to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS'))
	ON CONFLICT (name) DO NOTHING;
