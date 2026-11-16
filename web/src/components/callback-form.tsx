"use client";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { z } from "zod";
import { ArrowUpRight, CheckCircle2, LoaderCircle } from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { Label } from "@/components/ui/label";

const schema = z.object({
  name: z
    .string()
    .trim()
    .min(2, "Enter your name (at least 2 characters).")
    .max(120),
  phone: z
    .string()
    .trim()
    .refine(
      (value) =>
        /^(?:[6-9]\d{9}|\+[1-9]\d{7,14})$/.test(value.replace(/[\s()-]/g, "")),
      "Enter a valid phone number with country code, or a 10-digit Indian number.",
    ),
  email: z.union([
    z.literal(""),
    z.email("Enter a valid email address.").max(254),
  ]),
  message: z.string().max(2000, "Keep your message within 2,000 characters."),
  consent: z
    .boolean()
    .refine(Boolean, "Please allow us to contact you about this request."),
});
type Values = z.infer<typeof schema>;

export function CallbackForm({
  client = api,
  courseSlug,
  courseTitle,
  disabled = false,
}: {
  client?: typeof api;
  courseSlug?: string;
  courseTitle?: string;
  disabled?: boolean;
}) {
  const [receiptId, setReceiptId] = useState<string | null>(null);
  const [failure, setFailure] = useState("");
  const [unavailableCourse, setUnavailableCourse] = useState<string>();
  const [generalInsteadOf, setGeneralInsteadOf] = useState<string>();
  const activeCourseSlug =
    generalInsteadOf === courseSlug ? undefined : courseSlug;
  const courseUnavailable = Boolean(
    activeCourseSlug && unavailableCourse === activeCourseSlug,
  );
  const {
    register,
    handleSubmit,
    setError,
    formState: { errors, isSubmitting },
  } = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: {
      name: "",
      phone: "",
      email: "",
      message: "",
      consent: false,
    },
  });
  async function submit(values: Values) {
    if (courseUnavailable) return;
    setFailure("");
    try {
      const receipt = await client.requestCallback({
        name: values.name,
        phone: values.phone.replace(/[\s()-]/g, ""),
        ...(values.email.trim() ? { email: values.email.trim() } : {}),
        ...(values.message.trim() ? { message: values.message.trim() } : {}),
        ...(activeCourseSlug ? { course_slug: activeCourseSlug } : {}),
      });
      setReceiptId(receipt.id);
    } catch (error) {
      if (error instanceof ApiError) {
        for (const field of ["name", "phone", "email", "message"] as const) {
          if (error.fields?.[field])
            setError(field, { message: error.fields[field] });
        }
        if (
          error.status === 422 &&
          error.fields?.course_slug &&
          activeCourseSlug
        ) {
          setUnavailableCourse(activeCourseSlug);
          return;
        }
      }
      setFailure(
        error instanceof ApiError && error.status === 429
          ? "Please wait before trying again. You can also use our contact details below."
          : "We couldn’t confirm your request. Please try again later or contact us directly.",
      );
    }
  }
  const context = courseSlug ? (
    <p className="mb-5 rounded-lg bg-muted p-4 text-sm" aria-live="polite">
      {activeCourseSlug ? (
        <>
          {courseUnavailable
            ? "Unavailable course: "
            : "Your enquiry is about "}
          <strong>{courseTitle ?? courseSlug}</strong>.
        </>
      ) : (
        "General enquiry. No course is selected."
      )}
    </p>
  ) : null;
  if (receiptId)
    return (
      <>
        {context}
        <div
          role="status"
          className="rounded-xl border border-[#b4c7b6] bg-[#f0f6ef] p-8"
        >
          <CheckCircle2 className="mb-5 size-9 text-[#32613d]" />
          <h3 className="font-display text-3xl">Your request is received.</h3>
          <p className="mt-3 leading-7 text-muted-foreground">
            The LawyerBano team can now contact you about your enquiry. This is
            a callback request, not a scheduled appointment.
          </p>
          <p className="mt-5 break-all text-xs text-muted-foreground">
            Request reference: {receiptId}
          </p>
        </div>
      </>
    );
  return (
    <form onSubmit={handleSubmit(submit)} noValidate className="space-y-5">
      {context}
      {disabled && (
        <p
          role="status"
          className="rounded-lg border border-border bg-muted p-4 text-sm leading-6"
        >
          Callback requests are temporarily unavailable. Please use the phone or
          email details on this page.
        </p>
      )}
      <fieldset
        disabled={disabled || isSubmitting}
        className="space-y-5 disabled:opacity-60"
      >
        {courseUnavailable && (
          <div
            role="alert"
            className="space-y-4 rounded-lg border border-destructive/30 bg-destructive/5 p-4 text-sm"
          >
            <p>
              This course is unavailable for enquiries. Your details are still
              here. Choose a general enquiry to continue, then submit your
              request.
            </p>
            <Button
              type="button"
              variant="outline"
              className="h-auto min-h-11 whitespace-normal"
              onClick={() => {
                setGeneralInsteadOf(activeCourseSlug);
                setUnavailableCourse(undefined);
                setFailure("");
              }}
            >
              Continue as a general enquiry
            </Button>
          </div>
        )}
        <div className="grid gap-5 sm:grid-cols-2">
          <div className="space-y-2">
            <Label htmlFor="callback-name">Your name</Label>
            <Input
              id="callback-name"
              autoComplete="name"
              maxLength={120}
              aria-invalid={!!errors.name}
              aria-describedby={errors.name ? "name-error" : undefined}
              {...register("name")}
            />
            {errors.name && (
              <p id="name-error" className="field-error">
                {errors.name.message}
              </p>
            )}
          </div>
          <div className="space-y-2">
            <Label htmlFor="callback-phone">Phone number</Label>
            <Input
              id="callback-phone"
              type="tel"
              autoComplete="tel"
              placeholder="+91"
              maxLength={24}
              aria-invalid={!!errors.phone}
              aria-describedby={errors.phone ? "phone-error" : "phone-help"}
              {...register("phone")}
            />
            <p id="phone-help" className="text-xs text-muted-foreground">
              Include your country code outside India.
            </p>
            {errors.phone && (
              <p id="phone-error" className="field-error">
                {errors.phone.message}
              </p>
            )}
          </div>
        </div>
        <div className="space-y-2">
          <Label htmlFor="callback-email">Email (optional)</Label>
          <Input
            id="callback-email"
            type="email"
            autoComplete="email"
            maxLength={254}
            aria-invalid={!!errors.email}
            aria-describedby={errors.email ? "email-error" : undefined}
            {...register("email")}
          />
          {errors.email && (
            <p id="email-error" className="field-error">
              {errors.email.message}
            </p>
          )}
        </div>
        <div className="space-y-2">
          <Label htmlFor="callback-message">
            What would you like to know? (optional)
          </Label>
          <Textarea
            id="callback-message"
            rows={4}
            maxLength={2000}
            placeholder="Tell us about your learning interests or course questions."
            aria-invalid={!!errors.message}
            {...register("message")}
          />
          {errors.message && (
            <p className="field-error">{errors.message.message}</p>
          )}
        </div>
        <div>
          <label className="flex items-start gap-3 text-sm leading-6">
            <input
              type="checkbox"
              className="mt-1 size-4 shrink-0 accent-[#292929]"
              aria-describedby={errors.consent ? "consent-error" : undefined}
              {...register("consent")}
            />
            <span>
              I agree to be contacted by LawyerBano about this enquiry. This
              does not sign me up for promotional messages.
            </span>
          </label>
          {errors.consent && (
            <p id="consent-error" className="field-error mt-2">
              {errors.consent.message}
            </p>
          )}
        </div>
        {failure && (
          <p
            role="alert"
            className="rounded-lg border border-destructive/30 bg-destructive/5 p-4 text-sm text-destructive"
          >
            {failure}
          </p>
        )}
        <Button
          type="submit"
          disabled={courseUnavailable}
          size="lg"
          className="min-h-12 w-full justify-between px-5"
        >
          {isSubmitting ? "Sending request" : "Request a callback"}
          {isSubmitting ? (
            <LoaderCircle className="animate-spin" />
          ) : (
            <ArrowUpRight />
          )}
        </Button>
      </fieldset>
      <p className="text-xs leading-5 text-muted-foreground">
        Free callback request. No payment or appointment booking is required.
      </p>
    </form>
  );
}
