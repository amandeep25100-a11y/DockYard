# Deliberate port mismatch used by the runtime regression scenario: the image
# declares 8000 but the process binds 8080. Dockyard must diagnose the health
# failure from the container's own log line and repair the port, not guess it.
FROM python:3.11-slim

WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY app ./app

ENV PORT=8080
EXPOSE 8000
CMD ["uvicorn", "app.main:app", "--host", "0.0.0.0", "--port", "8080"]
