#!/usr/bin/env bash
# Print the errors of the bundled PostgreSQL. It writes its log to files in the pod, so no container log has them.
# DETAIL and STATEMENT lines can contain the stored data, so keep only the messages, without quoted text except the
# name of a unique constraint, and the lines of a deadlock report that have nothing but lock types and numbers.
set -euo pipefail

kubectl exec -i -n osac-infra deployment/postgres -c server -- sh <<'EOF'
header='^[-0-9:. ]+[A-Z]+ \[[0-9]+\] '
lock='((tuple \([0-9]+,[0-9]+\) of |page [0-9]+ of |extension of )?(relation|transaction) [0-9]+( of database [0-9]+)?|virtual transaction -?[0-9]+/[0-9]+|advisory lock \[[0-9]+,[0-9]+,[0-9]+,[0-9]+\]|object [0-9]+ of class [0-9]+ of database [0-9]+)'
grep -hE \
  -e "${header}(ERROR|FATAL|PANIC|LOG:  checkpoint complete|LOG:  database system)" \
  -e "(${header}DETAIL:  |^[[:space:]])Process [0-9]+ waits for [A-Za-z]+ on ${lock}; blocked by process [0-9]+\.\$" \
  /var/lib/pgsql/data/userdata/log/*.log |
  sed -E -e 's/(ERROR:  duplicate key value violates unique constraint) "([a-z0-9_]+)"$/\1 \2/' \
    -e 's/".*"/(removed)/' -e 's/".*/(removed)/' |
  tail -n 2000
EOF
