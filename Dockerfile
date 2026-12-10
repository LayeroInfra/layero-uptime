# Сборка — в образе с Go, запуск — в distroless: в итоговом образе только
# бинарник, без оболочки и менеджера пакетов.
FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/uptime .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/uptime /uptime
# Порт задаёт платформа в $PORT; 8080 — для запуска у себя.
ENV PORT=8080
EXPOSE 8080
USER nonroot
ENTRYPOINT ["/uptime"]
