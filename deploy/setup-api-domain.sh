#!/usr/bin/env bash
# One-time setup for https://api.callit.my on this VPS. Run as a user with sudo:
#   bash /home/eric/callit-backend/deploy/setup-api-domain.sh
# Before running: the DNS record  A  api.callit.my -> 62.171.156.198  must resolve.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"

echo "1/4 Checking DNS..."
IP=$(getent ahostsv4 api.callit.my | awk 'NR==1{print $1}')
if [ "$IP" != "62.171.156.198" ]; then
  echo "api.callit.my resolves to '${IP:-nothing}', expected 62.171.156.198. Add the DNS record and wait a few minutes."
  exit 1
fi

echo "2/4 Installing nginx site..."
sudo cp "$HERE/api.callit.my.conf" /etc/nginx/conf.d/api.callit.my.conf
sudo nginx -t
sudo systemctl reload nginx

echo "3/4 Getting the HTTPS certificate..."
sudo certbot --nginx -d api.callit.my --redirect --agree-tos --no-eff-email --register-unsafely-without-email -n

echo "4/4 Checking..."
sleep 2
curl -fsS https://api.callit.my/health && echo && echo "api.callit.my is live."
