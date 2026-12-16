# syntax=docker/dockerfile:1
# One image per tool server, selected with --build-arg SERVER=<name>:
#   docker build --build-arg SERVER=gitlab-mcp -t .../gitlab-mcp:TAG tools/
# SERVER is one of the commands in cmd/ (the tool servers, waker and
# setup-egress);
# browser-mcp needs --target browser and setup-browser --target setup-browser (below).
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

# browser-mcp needs Chromium, which distroless does not have. Build it with
#   docker build --build-arg SERVER=browser-mcp --target browser -t .../browser-mcp:TAG tools/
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

# setup-browser is the browser a person drives through the setup panel
# (ADR 0022). GitLab.com sits behind a Cloudflare check that never passes
# headless Chromium, so this image carries full Chrome (Chrome for Testing,
# the same 160.0.8195.19 as above) and Xvfb, a screen in memory for its
# window. Build it with
#   docker build --build-arg SERVER=setup-browser --target setup-browser -t .../setup-browser:TAG tools/
# The zip is pinned by its SHA-256 and the base by digest: move both on purpose.
FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS chrome
ARG CHROME_VERSION=160.0.8195.19
ARG CHROME_SHA256=ba295919382ff9695960754ef033405f1143183b7e2801aeafa73371850e7e88
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl unzip \
 && rm -rf /var/lib/apt/lists/*
RUN curl -fsSLo /chrome.zip "https://storage.googleapis.com/chrome-for-testing-public/${CHROME_VERSION}/linux64/chrome-linux64.zip" \
 && echo "${CHROME_SHA256}  /chrome.zip" | sha256sum -c - \
 && unzip -q /chrome.zip -d / \
 && mv /chrome-linux64 /opt/chrome

FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS setup-browser
# Chrome's own list of libraries (chrome-linux64/deb.deps), plus Xvfb.
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates fonts-liberation libasound2 libatk-bridge2.0-0 libatk1.0-0 \
      libatspi2.0-0 libcairo2 libcups2 libcurl4 libdbus-1-3 libexpat1 libgbm1 \
      libglib2.0-0 libgtk-3-0 libnspr4 libnss3 libpango-1.0-0 libudev1 libvulkan1 \
      libx11-6 libxcb1 libxcomposite1 libxdamage1 libxext6 libxfixes3 libxkbcommon0 \
      libxrandr2 xvfb \
 && rm -rf /var/lib/apt/lists/*
COPY --from=chrome /opt/chrome /opt/chrome
COPY --from=build /out/server /server
ENV BROWSER_CHROME_PATH=/opt/chrome/chrome \
    SETUP_BROWSER_XVFB=/usr/bin/Xvfb \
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
