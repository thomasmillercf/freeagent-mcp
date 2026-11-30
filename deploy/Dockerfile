# The binary is built on the dev box (CGO_ENABLED=0), so the NAS pulls no base image.
# No CA certificates are needed: FreeAgent is reached over plain HTTP via Caddy's
# internal relay, which does the TLS.
FROM scratch
COPY freeagent-mcp /freeagent-mcp
USER 1001:1001
ENV LISTEN_ADDR=:8080 FREEAGENT_TOKEN_PATH=/data/token.json CONNECTOR_STATE_PATH=/data/connector-state.json
ENTRYPOINT ["/freeagent-mcp", "serve-http"]
