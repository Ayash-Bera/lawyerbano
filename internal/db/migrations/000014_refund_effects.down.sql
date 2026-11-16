DROP TABLE app.refund_outbox;
ALTER TABLE app.refund_observations DROP CONSTRAINT refund_observations_pkey;
ALTER TABLE app.refund_observations ADD PRIMARY KEY(id);
