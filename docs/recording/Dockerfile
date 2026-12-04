# The image the recording is made in: VHS, pinned, with Go and a zoidberg built from this checkout,
# so the tape runs the real tool. Build it from the repository root (docs/recording/render.sh does).
# Go 1.27.4 (what go.mod asks for), by the digest of its multi-architecture image.
FROM golang:1.27.4@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -o /out/zoidberg ./cmd/zoidberg

# VHS v0.12.1, by the digest of its multi-architecture image.
FROM ghcr.io/charmbracelet/vhs:v0.12.1@sha256:ea49a6a1c529be83153e88321892b5585964418f0b9055e8c1e0d732194234a3
COPY --from=build /usr/local/go /usr/local/go
COPY --from=build /out/zoidberg /usr/local/bin/zoidberg
# The checkout, which the tape's tool uses as zoidberg's library: what a change makes `new` write is
# built against the change.
COPY . /src
ENV PATH=$PATH:/usr/local/go/bin ZB_SRC=/src
# An ordinary user, so that what the tool records of who ran it is not "root".
RUN useradd --create-home --shell /bin/bash sre
USER sre
