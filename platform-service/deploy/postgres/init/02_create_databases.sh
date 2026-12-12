#!/bin/sh
# Creates main_db and chat_db and decides who may CONNECT to it (database level).
set -eu

psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname postgres <<'SQL'
CREATE DATABASE main_db OWNER main_owner;

-- Every role can CONNECT (and create temp tables) by default: revoke that
-- from PUBLIC, then allow only the roles that belong here.
REVOKE CONNECT, TEMPORARY ON DATABASE main_db FROM PUBLIC;
GRANT  CONNECT ON DATABASE main_db TO main_owner, main_svc, worker_svc;

-- chat_db is reachable by the chat service only: main_svc and worker_svc
-- cannot even connect to it, and chat_svc cannot connect to main_db.
CREATE DATABASE chat_db OWNER chat_owner;
REVOKE CONNECT, TEMPORARY ON DATABASE chat_db FROM PUBLIC;
GRANT  CONNECT ON DATABASE chat_db TO chat_owner, chat_svc;
SQL
