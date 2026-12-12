-- +goose Up
CREATE TABLE sessions (
	id                TEXT PRIMARY KEY,
	agent_instance_id TEXT NOT NULL DEFAULT '',
	name              TEXT NOT NULL DEFAULT '',
	provider          TEXT NOT NULL DEFAULT '',
	model             TEXT NOT NULL DEFAULT '',
	created_at        INTEGER NOT NULL,
	updated_at        INTEGER NOT NULL
);
CREATE INDEX idx_sessions_agent ON sessions(agent_instance_id, created_at);

CREATE TABLE principals (
	id           TEXT PRIMARY KEY,
	display_name TEXT NOT NULL DEFAULT '',
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL
);

CREATE TABLE identity_bindings (
	channel      TEXT NOT NULL,
	user_id      TEXT NOT NULL,
	principal_id TEXT NOT NULL,
	created_at   INTEGER NOT NULL,
	PRIMARY KEY (channel, user_id)
);
CREATE INDEX idx_bindings_principal ON identity_bindings(principal_id, channel, user_id);

CREATE TABLE routes (
	session_key       TEXT PRIMARY KEY,
	agent_instance_id TEXT NOT NULL DEFAULT '',
	channel           TEXT NOT NULL DEFAULT '',
	surface_kind      TEXT NOT NULL DEFAULT '',
	surface_id        TEXT NOT NULL DEFAULT '',
	session_id        TEXT NOT NULL,
	created_at        INTEGER NOT NULL,
	updated_at        INTEGER NOT NULL
);
CREATE INDEX idx_routes_session ON routes(session_id);
CREATE INDEX idx_routes_agent ON routes(agent_instance_id, session_key);

CREATE TABLE events (
	session_id TEXT NOT NULL,
	seq        INTEGER NOT NULL,
	run_id     TEXT NOT NULL DEFAULT '',
	type       TEXT NOT NULL,
	payload    BLOB,
	raw        BLOB,
	PRIMARY KEY (session_id, seq)
);

CREATE TABLE blobs (
	key  TEXT PRIMARY KEY,
	data BLOB NOT NULL
);

CREATE TABLE credentials (
	scope TEXT NOT NULL,
	name  TEXT NOT NULL,
	value TEXT NOT NULL,
	PRIMARY KEY (scope, name)
);

-- +goose Down
DROP TABLE credentials;
DROP TABLE blobs;
DROP TABLE events;
DROP TABLE routes;
DROP TABLE identity_bindings;
DROP TABLE principals;
DROP TABLE sessions;
