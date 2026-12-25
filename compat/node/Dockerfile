FROM node:22-slim

WORKDIR /compat
COPY package.json ./
RUN npm install --no-audit --no-fund --loglevel=error

COPY *.mjs ./
USER node
