FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /ahorn . && mkdir /data

FROM scratch
# For HTTPS to Discord.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /ahorn /ahorn
COPY --from=build --chown=65534:65534 /data /data
USER 65534:65534
ENV AHORN_DB_PATH=/data/ahorn.db
VOLUME /data
ENTRYPOINT ["/ahorn"]
