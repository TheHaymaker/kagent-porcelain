# The requester web app: static files behind nginx, which also proxies /api
# (gRPC-Web and A2A) to the Workbench server so the app is same-origin.
#
# Build from the repository root: the app imports the shared component
# catalogue from catalogue/, outside web/.
#   docker build -f web/Dockerfile -t workbench-web .
FROM node:22-alpine AS build
WORKDIR /src/web
COPY web/package.json web/package-lock.json web/.npmrc ./
RUN npm ci
COPY catalogue /src/catalogue
COPY web/ ./
RUN npm run build

# Listens on 8080 as uid 101. Renders nginx/templates/*.template with
# envsubst at start, so API_UPSTREAM is set per deployment.
FROM nginxinc/nginx-unprivileged:1.27-alpine
ENV NGINX_ENVSUBST_OUTPUT_DIR=/etc/nginx/conf.d
# Overridden per deployment when Identity Platform sign-in is used (ADR 0005).
ENV AUTH_HANDLER_UPSTREAM=https://firebaseapp.com
# Without the waker sidecar: activity is ignored, and an unreachable server
# is a plain 502.
ENV WAKER_ACTIVITY="return 204;"
ENV WAKER_STARTING="return 502;"
# /mcp is not published unless the deployment says so (ADR 0005 amendment).
ENV MCP_ROUTE="return 404;"
# Without the Teams bot (ADR 0015), its endpoint does not exist.
ENV TEAMS_BOT="return 404;"
# Without a preview proxy (requirement 32), no host is the preview host.
ENV PREVIEW_SERVER_NAME=preview.invalid
ENV PREVIEW_UPSTREAM=http://127.0.0.1:9
COPY web/nginx/templates/ /etc/nginx/templates/
COPY --from=build /src/web/dist /usr/share/nginx/html
EXPOSE 8080
