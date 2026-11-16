export const checkoutIds = {
  quote: "11111111-1111-1111-1111-111111111111",
  order: "22222222-2222-2222-2222-222222222222",
  batch: "33333333-3333-3333-3333-333333333333",
  course: "44444444-4444-4444-4444-444444444444",
  student: "55555555-5555-5555-5555-555555555555",
  price: "66666666-6666-6666-6666-666666666666",
  policy: "77777777-7777-7777-7777-777777777777",
  tax: "88888888-8888-8888-8888-888888888888",
};
export function quoteFixture() {
  const now = Date.now();
  const at = (minutes: number) =>
    new Date(now + minutes * 60_000).toISOString();
  return {
    id: checkoutIds.quote,
    student_id: checkoutIds.student,
    course_id: checkoutIds.course,
    batch_id: checkoutIds.batch,
    course_title: "Controlled purchase fixture",
    batch_title: "Controlled future batch",
    price_version_id: checkoutIds.price,
    policy_version_id: checkoutIds.policy,
    tax_profile_version_id: checkoutIds.tax,
    course_revision: 3,
    batch_revision: 4,
    total_paise: 118001,
    currency: "INR",
    tax_inclusive: true,
    tax_breakdown: {
      base_paise: 100001,
      total_tax_paise: 18000,
      components: [{ label: "Controlled tax component", amount_paise: 18000 }],
    },
    refund_terms: "Controlled refund snapshot, not a published policy.",
    schedule_disclosure: "Controlled schedule, used only by automated tests.",
    timezone: "Asia/Kolkata",
    first_class_at: at(120),
    sales_close_at: at(60),
    issued_at: at(0),
    expires_at: at(15),
    server_now: at(0),
    access_years: 5,
    class_attendance_percent: 45,
    certificate_classes_percent: 45,
  };
}
export function orderFixture() {
  const quote = quoteFixture();
  return {
    id: checkoutIds.order,
    quote,
    status: "awaiting_payment",
    payment_status: "created",
    enrollment_state: null,
    reconciliation_state: "complete",
    review_reasons: [],
    purchase_confirmed_at: null,
    access_expires_at: null,
    provider_order_id: "order_controlled",
    revision: 1,
    created_at: quote.issued_at,
    updated_at: quote.issued_at,
    allowed_actions: { open_checkout: true, verify: true, reconcile: true },
    checkout: {
      key_id: "controlled_public_key",
      provider_order_id: "order_controlled",
      amount_paise: quote.total_paise,
      currency: "INR",
      expires_at: quote.expires_at,
    },
  };
}
