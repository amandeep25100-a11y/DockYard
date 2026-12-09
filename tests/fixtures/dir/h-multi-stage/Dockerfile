FROM alpine:3.20 AS builder
WORKDIR /src
COPY main.txt ./
RUN mkdir -p /out && cp main.txt /out/app.txt

FROM alpine:3.20
WORKDIR /app
COPY --from=builder /out/app.txt ./app.txt
CMD ["cat", "app.txt"]
