import { z } from "zod";

const batchSchema = z.object({
  id: z.string(),
  title: z.string(),
  starts_at: z.iso.datetime({ offset: true }),
  ends_at: z.iso.datetime({ offset: true }).nullable(),
  sales_close_at: z.iso.datetime({ offset: true }),
  price_paise: z.number().int().nonnegative().safe(),
  currency: z.literal("INR"),
  tax_inclusive: z.literal(true),
  access_years: z.literal(5),
  instructor_names: z.array(z.string()),
});
export const courseSchema = z.object({
  id: z.string(),
  slug: z.string(),
  title: z.string(),
  summary: z.string(),
  description: z.string(),
  image_url: z.string(),
  batches: z.array(batchSchema),
});
export type Course = z.infer<typeof courseSchema>;
export type Batch = z.infer<typeof batchSchema>;
export type CallbackRequest = {
  name: string;
  phone: string;
  email?: string;
  message?: string;
  course_slug?: string;
};
const capabilitiesSchema = z.object({
  authentication: z.boolean(),
  checkout: z.boolean(),
  callbacks: z.boolean(),
});
export type Capabilities = z.infer<typeof capabilitiesSchema>;
const errorSchema = z.object({
  request_id: z.string(),
  error: z.object({
    code: z.string(),
    message: z.string(),
    fields: z.record(z.string(), z.string()).optional(),
  }),
});

export class ApiError extends Error {
  constructor(
    public code: string,
    public status = 0,
    public requestId?: string,
    public fields?: Record<string, string>,
  ) {
    super(code);
    this.name = "ApiError";
  }
}

export function createApiClient(origin = process.env.NEXT_PUBLIC_API_BASE_URL) {
  async function request<T>(
    path: string,
    schema: z.ZodType<T>,
    init?: RequestInit,
  ): Promise<T> {
    if (!origin) throw new ApiError("not_configured");
    let response: Response;
    try {
      const base = new URL(origin);
      if (
        !["http:", "https:"].includes(base.protocol) ||
        base.username ||
        base.password
      )
        throw new Error("Invalid API origin");
      response = await fetch(new URL(path, base), {
        ...init,
        credentials: "include",
        cache: "no-store",
        signal: AbortSignal.timeout(8000),
        headers: {
          Accept: "application/json",
          ...(init?.body ? { "Content-Type": "application/json" } : {}),
          ...init?.headers,
        },
      });
    } catch {
      throw new ApiError("unreachable");
    }
    let body: unknown;
    try {
      body = await response.json();
    } catch {
      throw new ApiError("invalid_response", response.status);
    }
    if (!response.ok) {
      const parsed = errorSchema.safeParse(body);
      if (parsed.success)
        throw new ApiError(
          parsed.data.error.code,
          response.status,
          parsed.data.request_id,
          parsed.data.error.fields,
        );
      throw new ApiError("unavailable", response.status);
    }
    const parsed = z
      .object({ request_id: z.string(), data: schema })
      .safeParse(body);
    if (!parsed.success)
      throw new ApiError("invalid_response", response.status);
    return parsed.data.data;
  }
  return {
    courses(query: { q?: string; cursor?: string; limit?: number } = {}) {
      const params = new URLSearchParams({ limit: String(query.limit ?? 20) });
      if (query.q) params.set("q", query.q);
      if (query.cursor) params.set("cursor", query.cursor);
      return request(
        `/v1/courses?${params}`,
        z.object({
          courses: z.array(courseSchema),
          next_cursor: z.string().nullable(),
        }),
      );
    },
    course(slug: string) {
      return request(
        `/v1/courses/${encodeURIComponent(slug)}`,
        z.object({ course: courseSchema }),
      );
    },
    capabilities() {
      return request("/v1/capabilities", capabilitiesSchema);
    },
    requestCallback(payload: CallbackRequest) {
      return request(
        "/v1/callback-requests",
        z.object({ id: z.string(), status: z.literal("received") }),
        { method: "POST", body: JSON.stringify(payload) },
      );
    },
  };
}
export const api = createApiClient();
