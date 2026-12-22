# The demo's agent and its stand-in model. Stoplog itself is built from the
# repository's own Dockerfile (see docker-compose.yml).
FROM python:3.13-slim

RUN pip install --no-cache-dir --disable-pip-version-check openai==3.74.1

WORKDIR /demo
COPY agent.py mock_model.py ./

ENV PYTHONUNBUFFERED=1
USER nobody
CMD ["python", "agent.py"]
