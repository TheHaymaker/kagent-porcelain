# syntax=docker/dockerfile:1
# One image per tool server, selected with --build-arg SERVER=<name>:
#   docker build --build-arg SERVER=gitlab-mcp -t .../gitlab-mcp:TAG tools/
# SERVER is one of the commands in cmd/ (the tool servers, waker and
# setup-egress);
# browser-mcp and setup-browser also need --target browser (below).
ARG GO_VERSION=1.26

FROM golang:${GO_VERSION} AS build
ARG SERVER
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN test -n "${SERVER}" && test -d "cmd/${SERVER}" || (echo "set --build-arg SERVER to one of: $(ls cmd)" >&2; exit 1)
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X github.com/thehaymaker/kagent-porcelain/tools/internal/app.Version=${VERSION}" \
      -o /out/server ./cmd/${SERVER}

# browser-mcp and setup-browser need Chromium, which distroless does not have.
# Build them with
#   docker build --build-arg SERVER=browser-mcp --target browser -t .../browser-mcp:TAG tools/
#   docker build --build-arg SERVER=setup-browser --target browser -t .../setup-browser:TAG tools/
# chromedp's headless-shell image is Chromium's headless build and its
# libraries, nothing else. Pinned by digest, so a rebuild gets the same
# Chromium until this line changes (move it to a newer release on purpose).
FROM docker.io/chromedp/headless-shell:160.0.8195.19@sha256:d37e2e4618c3c2616e71c17a22df2689c5c22ce526972fb759b60d009251832b AS browser
COPY --from=build /out/server /server
ENV BROWSER_CHROME_PATH=/headless-shell/headless-shell \
    HOME=/tmp
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/server"]

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/server /server
# Numeric, so Kubernetes can verify runAsNonRoot (distroless's nonroot is 65532).
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/server"]
