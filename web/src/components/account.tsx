"use client";
import Link from "./document-policy-link";
import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useForm } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { z } from "zod";
import { ArrowUpRight, LockKeyhole, ShieldCheck } from "lucide-react";
import { ApiError } from "@/lib/api";
import type { Me, Operation, Role } from "@/lib/identity-contract";
import {
  safeReturnPath,
  completeProfilePath,
  purchaseReturnPath,
} from "@/lib/return-path";
import { useSession, signOut } from "./session-provider";
import { Button, buttonVariants } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";
import { Skeleton } from "./ui/skeleton";
import { Badge } from "./ui/badge";
import { ManagedSecurityEntry } from "./managed-security-entry";

export const roleNames: Record<Role, string> = {
  super_admin: "Super admin",
  admin: "Admin / Moderator",
  instructor: "Instructor",
  student: "Student",
};
export function RequestError({
  error,
  retry,
}: {
  error: unknown;
  retry?: () => void;
}) {
  const code = error instanceof ApiError ? error.code : "unavailable";
  const message =
    code === "revision_conflict"
      ? "This record changed. Reload it before making another change."
      : code === "last_super_admin"
        ? "The last active super admin cannot be removed or blocked."
        : code === "operation_conflict"
          ? "A different operation already uses this request reference. Reload the record."
          : error instanceof ApiError && error.status === 403
            ? "You do not have permission to view or change this information."
            : error instanceof ApiError && error.status === 429
              ? "Please wait before trying again."
              : "We could not confirm this request. Check the current record before trying again.";
  return (
    <div
      role="alert"
      className="rounded-lg border border-destructive/30 bg-destructive/5 p-5 text-sm leading-7"
    >
      <p>{message}</p>
      {retry && (
        <Button variant="outline" className="mt-3" onClick={retry}>
          Reload
        </Button>
      )}
    </div>
  );
}
export function SessionGate({
  children,
  roles,
  allowIncomplete = false,
  returnTo = "/account",
}: {
  children: React.ReactNode;
  roles?: Role[];
  allowIncomplete?: boolean;
  returnTo?: string;
}) {
  const { state, controller } = useSession();
  if (state.status === "loading" || state.status === "signing_out")
    return (
      <div role="status" className="space-y-4 p-8">
        <p>
          {state.status === "signing_out"
            ? "Signing out..."
            : "Checking your account..."}
        </p>
        <Skeleton className="h-24 w-full" />
      </div>
    );
  if (state.status !== "authenticated")
    return (
      <section className="surface p-8 text-center sm:p-12">
        <LockKeyhole className="mx-auto mb-5 size-9 text-[#7d602b]" />
        <h2 className="font-display text-3xl">Your account comes first.</h2>
        <p className="mx-auto mt-4 max-w-lg text-sm leading-7 text-muted-foreground">
          {state.status === "unavailable"
            ? state.code === "logout_unconfirmed"
              ? "We could not confirm sign-out. Private information is hidden. Retry to check your session."
              : "Sign in is required to access this workspace. Account access is not available yet, and no private learning or staff information is displayed here."
            : "Sign in is required to access this workspace."}
        </p>
        <div className="mt-6 flex flex-wrap justify-center gap-3">
          <Link
            className={buttonVariants()}
            href={`/login?return_to=${encodeURIComponent(safeReturnPath(returnTo))}`}
          >
            Account access <ArrowUpRight />
          </Link>
          {state.status === "unavailable" && (
            <Button
              variant="outline"
              onClick={() => void controller.bootstrap()}
            >
              Retry account check
            </Button>
          )}
        </div>
      </section>
    );
  if (roles && !roles.includes(state.me.account.role))
    return (
      <div role="alert" className="surface p-8">
        <h2 className="font-display text-3xl">
          You do not have access to this workspace.
        </h2>
        <p className="mt-4 text-sm text-muted-foreground">
          Your current account permissions do not allow this view.
        </p>
        <Link
          href="/account"
          className={buttonVariants({ variant: "outline", className: "mt-6" })}
        >
          Back to your account
        </Link>
      </div>
    );
  if (!allowIncomplete && !state.me.account.profile_complete)
    return (
      <div className="surface p-8">
        <h2 className="font-display text-3xl">Finish your account details.</h2>
        <p className="mt-4 text-sm leading-7 text-muted-foreground">
          Your name and phone number are required before accessing learning
          resources.
        </p>
        <Link
          href={completeProfilePath(returnTo)}
          className={buttonVariants({ className: "mt-6" })}
        >
          Complete your profile
        </Link>
      </div>
    );
  if (!allowIncomplete && !state.me.account.email_verified)
    return (
      <div className="surface p-8">
        <h2 className="font-display text-3xl">
          Email confirmation is required.
        </h2>
        <p className="mt-4 text-sm leading-7 text-muted-foreground">
          Your sign-in provider must confirm your email before protected course
          access is available.
        </p>
        <Button
          variant="outline"
          className="mt-5"
          onClick={() => void controller.bootstrap()}
        >
          Check account status
        </Button>
        <div className="mt-6">
          <ManagedSecurityEntry />
        </div>
      </div>
    );
  return children;
}
export function ManagedSignIn({
  returnTo,
  error,
}: {
  returnTo?: string;
  error?: string;
}) {
  const { state, controller } = useSession();
  const capability = useQuery({
    queryKey: ["capabilities"],
    queryFn: () => controller.client.capabilities(),
  });
  const canSignIn =
    !capability.isFetching && !capability.isError && capability.data?.authentication &&
    (state.status === "signed_out" || state.status === "reauthentication_required");
  if (state.status === "authenticated")
    return (
      <div className="space-y-6">
        <Badge variant="secondary">{roleNames[state.me.account.role]}</Badge>
        <h1 className="font-display text-4xl">
          Welcome back, {state.me.account.name || "learner"}.
        </h1>
        <Link
          className={buttonVariants({ size: "lg" })}
          href={
            state.me.account.profile_complete
              ? safeReturnPath(returnTo)
              : completeProfilePath(returnTo)
          }
        >
          Continue to your account <ArrowUpRight />
        </Link>
        <SignOutButton />
        {(safeReturnPath(returnTo) === "/account/security" || !state.me.account.email_verified) && (
          <ManagedSecurityEntry />
        )}
      </div>
    );
  return (
    <div className="space-y-6">
      <LockKeyhole
        className="mx-auto size-10 text-[#7d602b]"
        strokeWidth={1.5}
      />
      <p className="eyebrow">Your LawyerBano account</p>
      <h1 className="font-display text-4xl">
        {capability.isFetching || state.status === "loading" || state.status === "signing_out"
          ? "Preparing account access..."
          : canSignIn
            ? "A place for your learning."
            : "Account access is not available yet."}
      </h1>
      {error === "account_conflict" && (
        <p
          role="alert"
          className="rounded-lg bg-secondary p-4 text-sm leading-7"
        >
          Use your original sign-in method for this email. Your accounts have
          not been linked.
        </p>
      )}
      {error === "reauthentication_required" && (
        <p
          role="alert"
          className="rounded-lg bg-secondary p-4 text-sm leading-7"
        >
          Your session needs a fresh sign-in. Continue through the secure
          sign-in page.
        </p>
      )}
      {canSignIn ? (
        <>
          <p className="text-sm leading-7 text-muted-foreground">
            Continue to our managed sign-in page to access your account. New
            learners complete their name and phone details after registration.
          </p>
          <div className="flex flex-col gap-3">
            <a
              className={buttonVariants({ size: "lg" })}
              href={controller.client.loginUrl(returnTo)}
            >
              Continue to sign in <ArrowUpRight />
            </a>
            <a
              className={buttonVariants({ size: "lg", variant: "outline" })}
              href={controller.client.loginUrl(returnTo, true)}
            >
              Create an account
            </a>
          </div>
        </>
      ) : (
        <>
          <p className="text-sm leading-7 text-muted-foreground">
            You can explore published courses and request a callback while
            account access is being prepared.
          </p>
          {!capability.isPending && (
            <Button variant="outline" onClick={() => void capability.refetch()}>
              Check availability
            </Button>
          )}
        </>
      )}
      <ManagedSecurityEntry />
      <div>
        <Link href="/courses" className="text-link">
          Explore courses
        </Link>
      </div>
    </div>
  );
}
export function SignOutButton() {
  const { state, controller } = useSession();
  return (
    <Button
      variant="outline"
      disabled={state.status === "signing_out"}
      onClick={() => void signOut(controller)}
    >
      Sign out
    </Button>
  );
}
const profileSchema = z.object({
  name: z.string().trim().min(2, "Enter your name.").max(120),
  phone: z
    .string()
    .trim()
    .refine(
      (value) =>
        /^(?:[6-9]\d{9}|\+[1-9]\d{7,14})$/.test(value.replace(/[\s()-]/g, "")),
      "Enter a valid phone number with country code, or an Indian mobile number.",
    ),
});
export function ProfileForm({ returnTo }: { returnTo?: string }) {
  const { state } = useSession();
  const destination = purchaseReturnPath(returnTo);
  return (
    <SessionGate allowIncomplete returnTo={completeProfilePath(destination)}>
      {state.status === "authenticated" && (
        <ProfileEditor
          key={state.me.account.id}
          account={state.me.account}
          returnTo={destination}
        />
      )}
    </SessionGate>
  );
}
function ProfileEditor({
  account,
  returnTo,
}: {
  account: Me["account"];
  returnTo?: string;
}) {
  const { controller } = useSession();
  const revision = useRef(account.revision);
  const attempt = useRef({ body: "", key: "" });
  const [error, setError] = useState<unknown>();
  const [saved, setSaved] = useState(false);
  const [pending, setPending] = useState<Operation>();
  const {
    register,
    handleSubmit,
    setError: fieldError,
    reset,
    formState: { errors, isSubmitting },
  } = useForm<z.infer<typeof profileSchema>>({
    resolver: zodResolver(profileSchema),
    defaultValues: { name: account.name, phone: account.phone },
  });
  async function reload() {
    await controller.bootstrap();
    const current = controller.getSnapshot();
    if (current.status === "authenticated") {
      reset({ name: current.me.account.name, phone: current.me.account.phone });
      revision.current = current.me.account.revision;
      setError(undefined);
    }
  }
  async function submit(values: z.infer<typeof profileSchema>) {
    setError(undefined);
    setSaved(false);
    const body = {
      name: values.name,
      phone: values.phone.replace(/[\s()-]/g, ""),
      expected_revision: revision.current,
    };
    const serialized = JSON.stringify(body);
    if (attempt.current.body !== serialized)
      attempt.current = { body: serialized, key: crypto.randomUUID() };
    try {
      const result = await controller.updateProfile(body, attempt.current.key);
      if ("account" in result) {
        reset({ name: result.account.name, phone: result.account.phone });
        revision.current = result.account.revision;
        setSaved(true);
      } else setPending(result);
    } catch (failure) {
      setError(failure);
      if (failure instanceof ApiError)
        for (const field of ["name", "phone"] as const)
          if (failure.fields?.[field])
            fieldError(field, { message: failure.fields[field] });
    }
  }
  return (
    <form
      onSubmit={(event) => void handleSubmit(submit)(event)}
      noValidate
      className="surface space-y-6 p-6 sm:p-9"
    >
      <div>
        <p className="eyebrow">Account details</p>
        <h2 className="mt-3 font-display text-3xl">Make this account yours.</h2>
        <p className="mt-3 text-sm leading-7 text-muted-foreground">
          Your phone is collected for contact purposes. It is not verified and
          is not used to sign in.
        </p>
      </div>
      <div className="space-y-2">
        <Label htmlFor="profile-name">Your name</Label>
        <Input
          id="profile-name"
          autoComplete="name"
          maxLength={120}
          aria-invalid={!!errors.name}
          aria-describedby={errors.name ? "profile-name-error" : undefined}
          {...register("name")}
        />
        {errors.name && (
          <p id="profile-name-error" className="text-sm text-destructive">
            {errors.name.message}
          </p>
        )}
      </div>
      <div className="space-y-2">
        <Label htmlFor="profile-phone">Phone number</Label>
        <Input
          id="profile-phone"
          type="tel"
          autoComplete="tel"
          maxLength={30}
          aria-invalid={!!errors.phone}
          aria-describedby="profile-phone-help"
          {...register("phone")}
        />
        <p
          id="profile-phone-help"
          className={
            errors.phone
              ? "text-sm text-destructive"
              : "text-xs text-muted-foreground"
          }
        >
          {errors.phone?.message ??
            "Include the country code if outside India."}
        </p>
      </div>
      {error !== undefined && (
        <RequestError error={error} retry={() => void reload()} />
      )}
      {saved && (
        <p role="status" className="rounded-lg bg-secondary p-4 text-sm">
          Profile saved. Your account details are up to date.
        </p>
      )}
      {pending && (
        <OperationReceipt
          operation={pending}
          onConfirmed={async () => {
            await reload();
            setPending(undefined);
            setSaved(true);
          }}
        />
      )}
      <Button
        type="submit"
        size="lg"
        disabled={isSubmitting || pending?.status === "pending"}
      >
        {isSubmitting ? "Saving..." : "Save profile"}
      </Button>
      {account.profile_complete &&
        returnTo &&
        safeReturnPath(returnTo) !== "/account" && (
          <Link
            href={safeReturnPath(returnTo)}
            className={buttonVariants({
              variant: "outline",
              className: "ml-3",
            })}
          >
            Continue to your purchase
          </Link>
        )}
    </form>
  );
}
export function OperationReceipt({
  operation,
  onConfirmed,
}: {
  operation: Operation;
  onConfirmed: () => Promise<void>;
}) {
  const { controller } = useSession();
  const [current, setCurrent] = useState(operation);
  const [error, setError] = useState<unknown>();
  const [checking, setChecking] = useState(false);
  return (
    <div className="rounded-lg border border-border bg-secondary/50 p-5">
      <p role="status" className="text-sm">
        {current.status === "pending"
          ? "Pending confirmation. This change has not been confirmed."
          : "Change confirmed."}
      </p>
      <p className="mt-2 break-all text-xs text-muted-foreground">
        Request reference: {current.operation_id}
      </p>
      {current.status === "pending" && (
        <Button
          type="button"
          variant="outline"
          className="mt-4"
          disabled={checking}
          onClick={async () => {
            setChecking(true);
            setError(undefined);
            try {
              const result = await controller.request(() =>
                controller.client.operation(current.operation_id),
              );
              setCurrent(result);
              if (result.status === "confirmed") await onConfirmed();
            } catch (failure) {
              setError(failure);
            } finally {
              setChecking(false);
            }
          }}
        >
          Check confirmation
        </Button>
      )}
      {error !== undefined && <RequestError error={error} />}
    </div>
  );
}
export function AccountOverview({ security = false }: { security?: boolean }) {
  const { state } = useSession();
  return (
    <div className="space-y-7">
      {security && <ManagedSecurityEntry />}
      <SessionGate allowIncomplete returnTo={security ? "/account/security" : "/account"}>
      {state.status === "authenticated" && (
        <div className={security ? "space-y-7" : "grid gap-7 lg:grid-cols-[1.2fr_1fr]"}>
          <section className="surface p-7 sm:p-9">
            <Badge variant="secondary">
              {roleNames[state.me.account.role]}
            </Badge>
            <h2 className="mt-5 font-display text-3xl">
              {state.me.account.name || "Your account"}
            </h2>
            <dl className="mt-7 space-y-5 text-sm">
              <div>
                <dt className="text-muted-foreground">Email</dt>
                <dd className="mt-1 break-all">
                  {state.me.account.email || "Not provided"}{" "}
                  <span className="ml-2 text-xs">
                    {state.me.account.email_verified
                      ? "Confirmed"
                      : "Confirmation required"}
                  </span>
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Phone (unverified)</dt>
                <dd className="mt-1">
                  {state.me.account.phone ||
                    "Required to complete your profile"}
                </dd>
              </div>
            </dl>
            <div className="mt-8 flex flex-wrap gap-3">
              <Link
                className={buttonVariants()}
                href="/account/complete-profile"
              >
                Edit profile
              </Link>
              <SignOutButton />
            </div>
          </section>
          {!security && <section className="surface p-7 sm:p-9">
            <ShieldCheck className="size-8 text-[#7d602b]" />
            <h2 className="mt-5 font-display text-3xl">
              Continue from here
            </h2>
              <nav
                aria-label="Your workspaces"
                className="mt-6 flex flex-col gap-4"
              >
                <Link href="/learn" className="text-link">
                  Your learning space
                </Link>
                {state.me.account.role === "student" && (
                  <Link href="/assessments/purchases" className="text-link">
                    Your assessment purchases
                  </Link>
                )}
                {state.me.account.role === "instructor" && (
                  <Link href="/teach" className="text-link">
                    Instructor workspace
                  </Link>
                )}
                {["super_admin", "admin"].includes(state.me.account.role) && (
                  <Link href="/staff" className="text-link">
                    Staff workspace
                  </Link>
                )}
                <Link href="/account/security" className="text-link">
                  Account security
                </Link>
              </nav>
          </section>}
          <section className="surface p-7 lg:col-span-2">
            <h2 className="font-display text-2xl">
              Your current scoped permissions
            </h2>
            <p className="mt-3 text-sm text-muted-foreground">
              Permissions shown here come from your current account. Each action
              remains subject to server authorization.
            </p>
            {state.me.permissions.length ? (
              <ul className="mt-5 divide-y divide-border">
                {state.me.permissions.map((permission, index) => (
                  <li
                    key={index}
                    className="flex flex-wrap justify-between gap-3 py-3 text-sm"
                  >
                    <span>{permission.action}</span>
                    <span className="break-all text-muted-foreground">
                      {permission.scope.kind}
                      {permission.scope.id ? `: ${permission.scope.id}` : ""}
                    </span>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="mt-5 text-sm">
                No additional scoped permissions are currently listed.
              </p>
            )}
          </section>
        </div>
      )}
      </SessionGate>
    </div>
  );
}
