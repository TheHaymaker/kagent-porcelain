# kagent's bundled PostgreSQL image with pgvector compiled in (lessons, ADR
# 0011). Built FROM the exact image kagent installs, so an existing data
# directory carries over unchanged: the same postgres user (uid 70) and the
# same musl collation, which text indexes depend on. Debian-based pgvector
# images differ in both and must not be used on a database kagent created.
ARG BASE=postgres:18-alpine@sha256:9a8afca54e7861fd90fab5fdf4c42477a6b1cb7d293595148e674e0a3181de15
FROM ${BASE}
ARG PGVECTOR_VERSION=0.8.7
# OPTFLAGS="" keeps the build portable (no -march=native); with_llvm=no skips
# JIT bitcode, so clang and llvm are not needed.
RUN set -eux; \
    apk add --no-cache --virtual .build-deps build-base; \
    wget -qO /tmp/pgvector.tar.gz "https://github.com/pgvector/pgvector/archive/refs/tags/v${PGVECTOR_VERSION}.tar.gz"; \
    mkdir /tmp/pgvector; tar -xzf /tmp/pgvector.tar.gz -C /tmp/pgvector --strip-components=1; \
    make -C /tmp/pgvector OPTFLAGS="" with_llvm=no; \
    make -C /tmp/pgvector OPTFLAGS="" with_llvm=no install; \
    rm -rf /tmp/pgvector /tmp/pgvector.tar.gz; \
    apk del --no-network .build-deps; \
    test -f "$(pg_config --sharedir)/extension/vector.control"
