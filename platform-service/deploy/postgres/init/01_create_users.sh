#!/bin/sh
# Creates the Postgres roles. Runs once, on first start of an empty data
# directory, as the Postgres superuser (POSTGRES_USER).
#
#   main_owner  owns main_db and every schema/table in it; used ONLY by
#               migrations (make migrate-main). Never handed to a service.
#   main_svc    runtime role of the API (cmd/api).
#   worker_svc  runtime role of the notification worker (cmd/worker).
#   chat_owner  owns chat_db; used ONLY by migrations (make migrate-chat).
#   chat_svc    runtime role of the chat service (cmd/chat).
#
# Passwords come from the environment — never hardcode them here.
set -eu

: "${MAIN_OWNER_PASSWORD:?MAIN_OWNER_PASSWORD is required}"
: "${MAIN_SVC_PASSWORD:?MAIN_SVC_PASSWORD is required}"
: "${WORKER_SVC_PASSWORD:?WORKER_SVC_PASSWORD is required}"
: "${CHAT_OWNER_PASSWORD:?CHAT_OWNER_PASSWORD is required}"
: "${CHAT_SVC_PASSWORD:?CHAT_SVC_PASSWORD is required}"

psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname postgres \
  -v owner_pw="$MAIN_OWNER_PASSWORD" \
  -v main_pw="$MAIN_SVC_PASSWORD" \
  -v worker_pw="$WORKER_SVC_PASSWORD" \
  -v chat_owner_pw="$CHAT_OWNER_PASSWORD" \
  -v chat_pw="$CHAT_SVC_PASSWORD" <<'SQL'
CREATE ROLE main_owner LOGIN PASSWORD :'owner_pw'  NOSUPERUSER NOCREATEDB NOCREATEROLE;
CREATE ROLE main_svc   LOGIN PASSWORD :'main_pw'   NOSUPERUSER NOCREATEDB NOCREATEROLE;
CREATE ROLE worker_svc LOGIN PASSWORD :'worker_pw' NOSUPERUSER NOCREATEDB NOCREATEROLE;
CREATE ROLE chat_owner LOGIN PASSWORD :'chat_owner_pw' NOSUPERUSER NOCREATEDB NOCREATEROLE;
CREATE ROLE chat_svc   LOGIN PASSWORD :'chat_pw'   NOSUPERUSER NOCREATEDB NOCREATEROLE;
SQL
