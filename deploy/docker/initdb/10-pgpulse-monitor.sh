#!/bin/sh
# Runs once, when the postgres container initialises an empty data directory.
# Creates the least-privilege role PGPulse collectors connect as.
set -eu

psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d postgres -v pw="$PGPULSE_MONITOR_PASSWORD" <<'SQL'
CREATE ROLE pgpulse_monitor LOGIN PASSWORD :'pw';
GRANT pg_monitor TO pgpulse_monitor;
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
SQL
