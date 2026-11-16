CREATE TABLE app.courses (
 id uuid PRIMARY KEY,
 slug text UNIQUE NOT NULL CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND length(slug)<=120),
 title text NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
 summary text NOT NULL,
 description text NOT NULL,
 image_url text NOT NULL DEFAULT '',
 published boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE app.batches (
 id uuid PRIMARY KEY,
 course_id uuid NOT NULL REFERENCES app.courses(id),
 title text NOT NULL,
 starts_at timestamptz NOT NULL,
 ends_at timestamptz,
 sales_open_at timestamptz NOT NULL,
 sales_close_at timestamptz NOT NULL,
 price_paise bigint NOT NULL CHECK (price_paise>0 AND price_paise<=9000000000000000),
 currency text NOT NULL DEFAULT 'INR' CHECK(currency='INR'),
 tax_inclusive boolean NOT NULL DEFAULT true CHECK(tax_inclusive),
 access_years integer NOT NULL DEFAULT 5 CHECK(access_years=5),
 instructor_names text[] NOT NULL DEFAULT '{}',
 published boolean NOT NULL DEFAULT false,
 CHECK (sales_open_at<sales_close_at),
 CHECK (ends_at IS NULL OR ends_at>starts_at)
);
CREATE INDEX batches_course ON app.batches(course_id,starts_at);
CREATE INDEX courses_public_slug ON app.courses(slug) WHERE published;
CREATE VIEW app.public_courses WITH (security_barrier=true) AS
 SELECT id,slug,title,summary,description,image_url FROM app.courses WHERE published;
CREATE VIEW app.public_batches WITH (security_barrier=true) AS
 SELECT b.id,b.course_id,b.title,b.starts_at,b.ends_at,b.sales_close_at,b.price_paise,b.currency,b.tax_inclusive,b.access_years,b.instructor_names
 FROM app.batches b JOIN app.courses c ON c.id=b.course_id
 WHERE c.published AND b.published AND b.sales_open_at<=now() AND b.sales_close_at>now() AND b.starts_at>now();
GRANT SELECT ON app.public_courses,app.public_batches TO lawyerbano_runtime;
ALTER TABLE app.courses ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.batches ENABLE ROW LEVEL SECURITY;

CREATE TABLE app.callback_requests (
 id uuid PRIMARY KEY,
 name text NOT NULL CHECK(length(name) BETWEEN 2 AND 120),
 phone text NOT NULL CHECK(phone ~ '^\+[1-9][0-9]{7,14}$'),
 email text NOT NULL DEFAULT '' CHECK(length(email)<=254),
 message text NOT NULL DEFAULT '' CHECK(length(message)<=2000),
 course_id uuid REFERENCES app.courses(id),
 status text NOT NULL DEFAULT 'received' CHECK(status='received'),
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX callbacks_course ON app.callback_requests(course_id);
CREATE INDEX callbacks_created ON app.callback_requests(created_at);
CREATE TABLE app.rate_windows (
 key_hash bytea NOT NULL CHECK(octet_length(key_hash)=32),
 window_start timestamptz NOT NULL,
 hits integer NOT NULL CHECK(hits>0),
 PRIMARY KEY(key_hash,window_start)
);
CREATE INDEX rate_windows_expiry ON app.rate_windows(window_start);
GRANT INSERT ON app.callback_requests TO lawyerbano_runtime;
GRANT SELECT,INSERT,UPDATE ON app.rate_windows TO lawyerbano_runtime;
ALTER TABLE app.callback_requests ENABLE ROW LEVEL SECURITY;
CREATE POLICY callback_intake ON app.callback_requests FOR INSERT TO lawyerbano_runtime WITH CHECK (true);
ALTER TABLE app.rate_windows ENABLE ROW LEVEL SECURITY;
CREATE POLICY rate_counter_read ON app.rate_windows FOR SELECT TO lawyerbano_runtime USING(true);
CREATE POLICY rate_counter_insert ON app.rate_windows FOR INSERT TO lawyerbano_runtime WITH CHECK(true);
CREATE POLICY rate_counter_update ON app.rate_windows FOR UPDATE TO lawyerbano_runtime USING(true) WITH CHECK(true);
