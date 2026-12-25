# One image per client library or framework, so that none of them decides
# which version of another is installed. REQUIREMENTS names the list.
FROM python:3.12-slim

ARG REQUIREMENTS
COPY ${REQUIREMENTS} /tmp/requirements.txt
RUN pip install --no-cache-dir --disable-pip-version-check -r /tmp/requirements.txt

WORKDIR /compat
COPY *.py ./

# Frameworks that keep files of their own write them under HOME.
ENV PYTHONUNBUFFERED=1 HOME=/tmp
USER nobody
