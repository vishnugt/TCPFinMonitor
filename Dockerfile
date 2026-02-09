FROM alpine:latest

WORKDIR /app

# Copy pre-built binary and assets
COPY keepalive-server .
COPY templates/ ./templates/
COPY static/ ./static/

EXPOSE 8080

CMD ["./keepalive-server"]
