FROM golang:1.27.5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/senddock ./cmd/senddock && mkdir /out/data && chown 65532:65532 /out/data && chmod 700 /out/data
FROM scratch
COPY --from=build /out/senddock /senddock
COPY --from=build --chown=65532:65532 /out/data/ /data/
USER 65532:65532
ENTRYPOINT ["/senddock"]
CMD ["hub","--listen","0.0.0.0:8787","--behind-proxy","--data","/data","--quota-gib","2","--file-gib","1","--reserve-mib","2048","--history","168h"]
