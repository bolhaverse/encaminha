# --- build -------------------------------------------------------------------
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum VERSION ./
RUN go mod download
COPY *.go CHANGELOG.md ./
COPY internal ./internal
COPY backend ./backend
COPY backends ./backends
COPY templates ./templates
COPY assets ./assets
ARG BUILD=dev
# The memory backend is for development only: production images leave it out.
RUN CGO_ENABLED=0 go build -trimpath -tags no_memory -ldflags="-s -w -X main.build=${BUILD}" -o /encaminha .

# --- runtime -----------------------------------------------------------------
# distroless static: no shell, ca-certs + a nonroot user, tiny.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /encaminha /encaminha
USER 65532:65532  # distroless "nonroot"
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --retries=3 CMD ["/encaminha", "-healthcheck"]
ENTRYPOINT ["/encaminha"]
