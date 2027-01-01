import "server-only";
import { resolveSiteMode } from "./site-mode";

export const siteMode = resolveSiteMode(process.env.LAWYERBANO_SITE_MODE);
