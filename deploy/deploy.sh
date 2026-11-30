#!/usr/bin/env bash
# Build and redeploy the connector on a TrueNAS box. Run from the repo root.
# The chmod runs after unpacking because the dataset's ACL overrides the
# archived modes, and the container user (1001) must be able to run the binary.
# Settings come from .env (never committed):
#   DEPLOY_SSH=user@nas-host           ssh target
#   DEPLOY_DIR=/path/to/freeagent-mcp  folder holding app/, data/ and .env
#   DEPLOY_APP=freeagent-mcp           TrueNAS app name (optional)
#   PUBLIC_URL=https://...             used for the health check
set -euo pipefail
set -a; [ -f .env ] && . ./.env; set +a
: "${DEPLOY_SSH:?set DEPLOY_SSH in .env}" "${DEPLOY_DIR:?set DEPLOY_DIR in .env}"
APP=${DEPLOY_APP:-freeagent-mcp}
go test ./...
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o deploy/freeagent-mcp .
tar -C deploy -c freeagent-mcp Dockerfile | ssh "$DEPLOY_SSH" "tar -x -C $DEPLOY_DIR/app && chmod 755 $DEPLOY_DIR/app/freeagent-mcp && chmod 644 $DEPLOY_DIR/app/Dockerfile && midclt call -j app.redeploy $APP"
rm deploy/freeagent-mcp
[ -n "${PUBLIC_URL:-}" ] && curl -sS -m 10 -o /dev/null -w 'health: %{http_code}\n' "$PUBLIC_URL/.well-known/oauth-authorization-server" || true
