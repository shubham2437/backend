#!/bin/sh
# Proves the role model against a running database (make test-isolation).
# Expects PGHOST/PGPORT to point at the server and the passwords in the
# environment (the Makefile loads deploy/env/postgres.env).
set -u

: "${CHAT_OWNER_PASSWORD:?}" "${CHAT_SVC_PASSWORD:?}" "${POSTGRES_USER:?}" "${POSTGRES_PASSWORD:?}" "${MAIN_OWNER_PASSWORD:?}" "${MAIN_SVC_PASSWORD:?}" "${WORKER_SVC_PASSWORD:?}"
HOST=${PGHOST:-localhost}; PORT=${PGPORT:-5432}
fail=0

# run <user> <password> <db> <sql>  -> exit status of psql
run() { PGPASSWORD="$2" psql -h "$HOST" -p "$PORT" -U "$1" -d "$3" -v ON_ERROR_STOP=1 -qAt -c "$4" >/dev/null 2>&1; }
# Wrap so the last arg is a label: ok user pw db sql label
ok()   { if run "$1" "$2" "$3" "$4"; then echo "  ok    $5"; else echo "  FAIL  $5 (expected to work)"; fail=1; fi; }
deny() { if run "$1" "$2" "$3" "$4"; then echo "  FAIL  $5 (expected to be denied)"; fail=1; else echo "  ok    $5"; fi; }

# A denied check must fail because of permissions, not because the server is
# unreachable — so bail out early if the owner cannot even connect.
PGPASSWORD="$MAIN_OWNER_PASSWORD" psql -h "$HOST" -p "$PORT" -U main_owner -d main_db -qAt -c "SELECT 1" >/dev/null 2>&1 \
  || { echo "cannot connect to main_db as main_owner at $HOST:$PORT (is it up and migrated?)"; exit 1; }

C=$CHAT_SVC_PASSWORD; CO=$CHAT_OWNER_PASSWORD; M=$MAIN_SVC_PASSWORD; W=$WORKER_SVC_PASSWORD; O=$MAIN_OWNER_PASSWORD
echo "main_svc"
ok   main_svc   "$M" main_db "SELECT 1 FROM auth.users LIMIT 1"                         "SELECT auth.users"
ok   main_svc   "$M" main_db "SELECT 1 FROM business.businesses LIMIT 1"                "SELECT business.businesses"
ok   main_svc   "$M" main_db "SELECT 1 FROM notifications.jobs LIMIT 1"                 "SELECT notifications.jobs"
ok   main_svc   "$M" main_db "DELETE FROM notifications.jobs WHERE false"               "DELETE notifications.jobs"
ok   main_svc   "$M" main_db "SELECT 1 FROM store.stores LIMIT 1"                       "SELECT store.stores"
ok   main_svc   "$M" main_db "SELECT 1 FROM catalog.products LIMIT 1"                   "SELECT catalog.products"
ok   main_svc   "$M" main_db "SELECT 1 FROM inventory.stock_levels LIMIT 1"             "SELECT inventory.stock_levels"
ok   main_svc   "$M" main_db "SELECT 1 FROM commerce.orders LIMIT 1"                    "SELECT commerce.orders"
ok   main_svc   "$M" main_db "SELECT nextval('commerce.order_no_seq')"                  "USAGE commerce.order_no_seq"
deny main_svc   "$M" main_db "CREATE TABLE auth.evil (id int)"                          "CREATE TABLE in auth"
deny main_svc   "$M" main_db "CREATE TABLE public.evil (id int)"                        "CREATE TABLE in public"
deny main_svc   "$M" main_db "CREATE SCHEMA evil"                                       "CREATE SCHEMA"
deny main_svc   "$M" main_db "ALTER TABLE auth.users ADD COLUMN evil int"               "ALTER TABLE"
deny main_svc   "$M" main_db "DROP TABLE auth.users"                                    "DROP TABLE"
deny main_svc   "$M" main_db "TRUNCATE auth.users"                                      "TRUNCATE (not granted)"
echo "worker_svc"
ok   worker_svc "$W" main_db "SELECT 1 FROM notifications.jobs LIMIT 1"                 "SELECT notifications.jobs"
ok   worker_svc "$W" main_db "UPDATE notifications.jobs SET attempts = attempts WHERE false" "UPDATE notifications.jobs"
deny worker_svc "$W" main_db "DELETE FROM notifications.jobs WHERE false"               "DELETE notifications.jobs"
ok   worker_svc "$W" main_db "UPDATE network.invites SET status = status WHERE false" "UPDATE network.invites"
ok   worker_svc "$W" main_db "SELECT 1 FROM inventory.stock_levels LIMIT 1"             "SELECT inventory.stock_levels"
deny worker_svc "$W" main_db "INSERT INTO network.invites (seller_id) VALUES (NULL)"    "INSERT network.invites"
deny worker_svc "$W" main_db "UPDATE inventory.stock_levels SET on_hand = on_hand WHERE false" "UPDATE inventory.stock_levels"
deny worker_svc "$W" main_db "SELECT 1 FROM catalog.products LIMIT 1"                   "SELECT catalog.products"
deny worker_svc "$W" main_db "SELECT 1 FROM auth.users LIMIT 1"                         "SELECT auth.users"
deny worker_svc "$W" main_db "SELECT 1 FROM business.businesses LIMIT 1"                "SELECT business.businesses"
deny worker_svc "$W" main_db "CREATE TABLE notifications.evil (id int)"                 "CREATE TABLE in notifications"
deny worker_svc "$W" main_db "DROP TABLE notifications.jobs"                            "DROP TABLE"
echo "main_owner"
ok   main_owner "$O" main_db "CREATE TABLE auth.iso_probe (id int); DROP TABLE auth.iso_probe" "CREATE/DROP in auth"
echo "chat_svc"
ok   chat_svc   "$C" chat_db "SELECT 1 FROM chat.messages LIMIT 1"                      "SELECT chat.messages"
ok   chat_svc   "$C" chat_db "DELETE FROM chat.messages WHERE false"                    "DELETE chat.messages"
deny chat_svc   "$C" chat_db "CREATE TABLE chat.evil (id int)"                          "CREATE TABLE in chat"
deny chat_svc   "$C" chat_db "CREATE TABLE public.evil (id int)"                        "CREATE TABLE in public"
deny chat_svc   "$C" chat_db "DROP TABLE chat.messages"                                 "DROP TABLE"
echo "chat_owner"
ok   chat_owner "$CO" chat_db "CREATE TABLE chat.iso_probe (id int); DROP TABLE chat.iso_probe" "CREATE/DROP in chat"
echo "database CONNECT"
deny main_svc   "$M" chat_db "SELECT 1"                                                 "main_svc cannot CONNECT to chat_db"
deny worker_svc "$W" chat_db "SELECT 1"                                                 "worker_svc cannot CONNECT to chat_db"
deny chat_svc   "$C" main_db "SELECT 1"                                                 "chat_svc cannot CONNECT to main_db"
deny main_owner "$O" chat_db "SELECT 1"                                                 "main_owner cannot CONNECT to chat_db"
PGPASSWORD="$POSTGRES_PASSWORD" psql -h "$HOST" -p "$PORT" -U "$POSTGRES_USER" -d postgres -qAt \
  -c "CREATE ROLE iso_probe LOGIN PASSWORD 'iso_probe'" >/dev/null 2>&1
deny iso_probe iso_probe main_db "SELECT 1" "unrelated role cannot CONNECT to main_db"
PGPASSWORD="$POSTGRES_PASSWORD" psql -h "$HOST" -p "$PORT" -U "$POSTGRES_USER" -d postgres -qAt \
  -c "DROP ROLE iso_probe" >/dev/null 2>&1

[ "$fail" -eq 0 ] && echo "isolation: all checks passed" || { echo "isolation: FAILED"; exit 1; }
