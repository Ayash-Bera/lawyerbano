FROM postgres:17.12-bookworm@sha256:b05ed042e6779f57c6a9b67eb475035c254a7ac8b6dfb1280491aa5bd83da3b8
ARG AO_SESSION_ID=local-lawyerbano
LABEL ao.session=$AO_SESSION_ID
ADD https://raw.githubusercontent.com/pgmq/pgmq/v1.5.1/pgmq-extension/pgmq.control /usr/share/postgresql/17/extension/pgmq.control
ADD https://raw.githubusercontent.com/pgmq/pgmq/v1.5.1/pgmq-extension/sql/pgmq.sql /usr/share/postgresql/17/extension/pgmq--1.5.1.sql
RUN printf '%s\n' \
    '978c8472be9801c5c321b99a084da46d09ecec018a0f935c76ac259ff85e7385  /usr/share/postgresql/17/extension/pgmq.control' \
    '65b9302faa660539584769a572b57f2df76ccf1b3a2153c37cefc57b8db633e9  /usr/share/postgresql/17/extension/pgmq--1.5.1.sql' \
    | sha256sum -c - \
    && chmod 0644 /usr/share/postgresql/17/extension/pgmq.control /usr/share/postgresql/17/extension/pgmq--1.5.1.sql
