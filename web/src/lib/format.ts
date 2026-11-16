import { paiseToRupees } from "./catalogue-money";

export function formatMoney(paise: number) {
  const [whole, fraction] = paiseToRupees(paise).split(".");
  const amount = new Intl.NumberFormat("en-IN", {
    style: "currency",
    currency: "INR",
    maximumFractionDigits: 0,
  }).format(BigInt(whole));
  return fraction === "00" ? amount : `${amount}.${fraction}`;
}
export function formatDate(value: string, timeZone = "Asia/Kolkata") {
  return new Intl.DateTimeFormat("en-IN", {
    day: "numeric",
    month: "short",
    year: "numeric",
    hour: "numeric",
    minute: "2-digit",
    timeZone,
  }).format(new Date(value));
}
