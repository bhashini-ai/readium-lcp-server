# syntax=docker/dockerfile:1
# One release artifact for both processes. The build script sends tracked Go sources only.
FROM golang:1.25-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ENV CGO_ENABLED=0
RUN go test -mod=readonly ./internal/database ./internal/hosting ./lcpserver/... ./lsdserver/... \
 && go build -trimpath -mod=readonly -o /out/lcpserver ./lcpserver \
 && go build -trimpath -mod=readonly -o /out/lsdserver ./lsdserver

FROM alpine:3.22
COPY --from=build /out/ /app/
ARG REVISION
LABEL org.opencontainers.image.revision=$REVISION
USER 10001:10001
WORKDIR /app
ENV READIUM_MANAGED=1
CMD ["/app/lcpserver","check"]
