// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "../session-provider";
import { AssessmentCatalogue } from "./catalogue";
import { CertificatePresentation, SampleCertificate } from "./certificate";
import { AssessmentCertificatesPage, AssessmentVerifyPage } from "./certificates";
import { passMark } from "./common";
import { assessmentChoiceFixture, assessmentOfferFixture, assessmentQuizCertificateFixture, assessmentQuizOfferFixture } from "../../../tests/assessment-fixture";
import { jsonReply, sessionFixture } from "../../../tests/session-fixture";

const navigation = vi.hoisted(() => ({ push: vi.fn() }));
vi.mock("next/navigation", () => ({ useRouter: () => navigation, usePathname: () => "/" }));
beforeEach(() => { vi.stubEnv("NEXT_PUBLIC_APP_PROFILE", "local"); vi.stubEnv("NEXT_PUBLIC_PLATFORM_URL", "http://127.0.0.1:3000"); });
afterEach(() => { cleanup(); sessionStorage.clear(); vi.unstubAllGlobals(); vi.unstubAllEnvs(); vi.clearAllMocks(); });
function setup(children: React.ReactNode, handle: (url: URL) => Response | undefined, signedIn = false) {
  vi.stubGlobal("fetch", async (url: URL) => {
    if (url.pathname === "/v1/me") return signedIn ? jsonReply(sessionFixture()) : jsonReply({ code: "unauthorized", message: "Signed out" }, 401);
    if (url.pathname === "/v1/capabilities") return jsonReply({ authentication: false, staff: false, staff_catalogue: false, instructor_catalogue: false, checkout: false, callbacks: false });
    return handle(url) ?? jsonReply({ code: "not_found", message: "Unit route unavailable" }, 404);
  });
  render(<SessionProvider controller={createSessionController({ client: createApiClient("http://localhost:8080") })}>{children}</SessionProvider>);
}

it("shows the exact count threshold and reads catalogue prices from the current single choice", async () => {
  const offer = assessmentQuizOfferFixture();
  const single = { ...assessmentChoiceFixture(), kind: "single", total_paise: 99900, items: [{ offer_id: offer.id, title: offer.title, amount_paise: 99900 }] };
  setup(<AssessmentCatalogue />, url => url.pathname === "/v1/assessment-offers" ? jsonReply({ offers: [offer] }) : url.pathname.endsWith("/choices") ? jsonReply({ choices: [single] }) : undefined);
  expect(await screen.findByText("₹999")).toBeVisible();
  expect(screen.getByText("8 of 15 correct")).toBeVisible();
  expect(screen.getByText("10 minutes")).toBeVisible();
  await userEvent.click(screen.getByRole("radio", { name: "Advocate" }));
  await userEvent.click(screen.getByRole("radio", { name: "Civil" }));
  expect(screen.getByRole("link", { name: "View this assessment" })).toHaveAttribute("href", `/assessments/${offer.id}`);
  expect(passMark(assessmentOfferFixture())).toBe("50%");
});

it("does not substitute an advertised price when choices are unavailable", async () => {
  setup(<AssessmentCatalogue />, url => url.pathname === "/v1/assessment-offers" ? jsonReply({ offers: [assessmentQuizOfferFixture()] }) : undefined);
  expect(await screen.findByText("Check the current purchase options on the details page.")).toBeVisible();
  expect(screen.queryByText("₹999")).not.toBeInTheDocument();
  expect(screen.queryByText(/drafts|Great score/i)).not.toBeInTheDocument();
});

it("keeps a configured sample visibly unissued without inventing a score", () => {
  const offer = assessmentQuizOfferFixture();
  render(<SampleCertificate name="Practice Learner" title={offer.title} quiz={offer.quiz} />);
  expect(screen.getByText(offer.quiz!.certificate_title)).toBeVisible();
  expect(screen.getByText("Sample design. No credential has been issued.")).toBeVisible();
  expect(screen.getByRole("figure").querySelector(".lb-certificate")).toHaveAttribute("data-sample", "true");
  expect(screen.getAllByText("SAMPLE")).toHaveLength(1);
  expect(screen.queryByText(/passed the LawyerBano|score of \d/)).not.toBeInTheDocument();
});

it("renders immutable award metadata without adding scores, legal copy or links to the document", () => {
  const certificate = assessmentQuizCertificateFixture();
  render(<CertificatePresentation certificate={certificate} />);
  const figure = screen.getByRole("figure");
  const document = figure.querySelector(".lb-certificate")!;
  expect(document).toHaveAttribute("data-sample", "false");
  expect(document).toHaveTextContent("Practice Learner");
  expect(document).toHaveTextContent(`For successful completion of the ${certificate.assessment_title}.`);
  expect(document).toHaveTextContent("Issue date31 December 2026");
  expect(figure).toHaveTextContent(certificate.certificate_number!);
  expect(document).not.toHaveTextContent(/score|53\.33|accreditation|licence|verify|Rohan Malhotra|Kavya Menon/i);
  expect(within(figure).queryByRole("link")).not.toBeInTheDocument();
  expect(within(figure).getByRole("img")).toHaveAttribute("src", "/lawyerbano-logo-white.png");
});

it("uses the same document markup for final and sample variants", () => {
  const certificate = assessmentQuizCertificateFixture();
  const { container, rerender } = render(<CertificatePresentation certificate={certificate} />);
  const final = container.querySelector(".lb-certificate")!.innerHTML;
  rerender(<CertificatePresentation certificate={certificate} sample />);
  expect(container.querySelector(".lb-certificate")).toHaveAttribute("data-sample", "true");
  expect(container.querySelector(".lb-certificate")!.innerHTML).toBe(final);
});

it.each(["sample", "issued", "historical"] as const)("shows current issuer names with blank signature space on the %s certificate", variant => {
  const record = assessmentQuizCertificateFixture();
  const certificate = variant === "sample" ? undefined : variant === "historical" ? { ...record, assessment_title: undefined, certificate_number: undefined, result: undefined } : record;
  render(<CertificatePresentation certificate={certificate} />);
  const signatories = screen.getByRole("region", { name: "Signatories" });
  expect(Array.from(signatories.querySelectorAll(".lb-signatory"), item => item.textContent)).toEqual(["Somdutta Biswas", "Soumyabrata Ghosh"]);
  expect(Array.from(signatories.querySelectorAll(".lb-role"), item => item.textContent)).toEqual(["Founder", "CEO"]);
  expect(signatories.querySelector("img, svg, canvas, input")).toBeNull();
  expect(signatories).not.toHaveTextContent(/signed|approved on/i);
});

it("retains the historical title, ID and UTC issue date without inventing quiz metadata", () => {
  const certificate = { ...assessmentQuizCertificateFixture(), title: "Historical Basic assessment", assessment_title: undefined, certificate_number: undefined, result: undefined };
  render(<CertificatePresentation certificate={certificate} />);
  const document = screen.getByRole("figure").querySelector(".lb-certificate")!;
  expect(document).toHaveTextContent("Certificate ofAssessment");
  expect(document).toHaveTextContent(`For successful completion of the ${certificate.title}.`);
  expect(document).toHaveTextContent("Issue date30 December 2026");
  expect(document).toHaveTextContent(certificate.id);
});

it("accepts a printed certificate number without changing the verification route", async () => {
  const certificate = assessmentQuizCertificateFixture();
  setup(<AssessmentVerifyPage />, () => undefined);
  await userEvent.type(screen.getByRole("textbox", { name: "Certificate reference" }), certificate.certificate_number!);
  await userEvent.click(screen.getByRole("button", { name: "Check certificate" }));
  expect(navigation.push).toHaveBeenCalledWith(`/assessments/verify/${certificate.id}`);
});

it("retains historical certificates beside the new quiz records", async () => {
  const certificate = assessmentQuizCertificateFixture();
  const legacy = { ...certificate, id: "99999999-9999-4999-8999-999999999999", title: "Historical Basic assessment", assessment_title: undefined, certificate_number: undefined, result: undefined };
  setup(<AssessmentCertificatesPage />, url => url.pathname.endsWith("assessment-entitlements") ? jsonReply({ entitlements: [] }) : url.pathname.endsWith("assessment-certificates") ? jsonReply({ certificates: [legacy, certificate] }) : undefined, true);
  await waitFor(() => expect(screen.getAllByRole("button", { name: "Download certificate" })).toHaveLength(2));
  expect(screen.getByRole("heading", { name: legacy.title })).toBeVisible();
  expect(screen.getByRole("heading", { name: certificate.title })).toBeVisible();
  expect(screen.getByText(`Reference: ${legacy.id}`)).toBeVisible();
  expect(screen.getByText(`Reference: ${certificate.certificate_number}`)).toBeVisible();
  const verification = screen.getAllByRole("link", { name: "View public verification" });
  expect(verification.map(link => link.getAttribute("href"))).toEqual([`/assessments/verify/${legacy.id}`, `/assessments/verify/${certificate.id}`]);
});
