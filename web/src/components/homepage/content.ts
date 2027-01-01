export const MAIN_ORIGIN = "https://lawyerbano.com";
export const BUNDLES_ORIGIN = "https://bundles.lawyerbano.com";

export const quizCategories = [
  {
    "area": "Civil law",
    "title": "Certified Civil Lawyer Certification Assesment"
  },
  {
    "area": "Criminal law",
    "title": "Certified Criminal Lawyer Certification Assesment"
  },
  {
    "area": "Corporate law",
    "title": "Certified Corporate Lawyer Certification Assesment"
  },
  {
    "area": "Cyber crime",
    "title": "Certified Cyber Crime Lawyer Certification Assesment"
  },
  {
    "area": "Income tax",
    "title": "Certified Income Tax Lawyer Certification Assesment"
  },
  {
    "area": "Students",
    "title": "Certified in Legal Fundamentals Assesment"
  },
  {
    "area": "Human resources",
    "title": "Certified HR Assesment"
  },
  {
    "area": "Business",
    "title": "Certified Law-Smart Entrepreneur Assesment"
  }
] as const;

export const courses = [
  {
    title: "Beginner's Guide to Law: Understanding India's Legal Framework",
    href: `${MAIN_ORIGIN}/courses/beginners-guide-to-law/`,
    image: "/homepage/beginners-law.png",
  },
  {
    title: "Module 1 - Court & Filing Basics",
    href: `${MAIN_ORIGIN}/courses/module-1-court-filing-basics/`,
    image: "/homepage/court-filing.png",
  },
  {
    title: "Practical Law for Junior Advocates: Drafting, Filing & Court Procedures",
    href: `${MAIN_ORIGIN}/courses/practical-law-for-junior-advocates-drafting-filing-court-procedures/`,
    image: "/homepage/practical-law.png",
  },
] as const;

export const policies = [
  {
    "title": "Website details",
    "url": "https://lawyerbano.com/website-details/"
  },
  {
    "title": "Terms & conditions",
    "url": "https://lawyerbano.com/terms/"
  },
  {
    "title": "Privacy policy",
    "url": "https://lawyerbano.com/privacy-policy/"
  },
  {
    "title": "Payment terms",
    "url": "https://lawyerbano.com/payment-terms/"
  },
  {
    "title": "Cancellation & refunds",
    "url": "https://lawyerbano.com/refund_returns/"
  },
  {
    "title": "Course enrollment & access",
    "url": "https://lawyerbano.com/course-enrollment-and-access/"
  },
  {
    "title": "Service delivery",
    "url": "https://lawyerbano.com/service-delivery/"
  },
  {
    "title": "Grievance redressal",
    "url": "https://lawyerbano.com/grievance-redressal/"
  },
  {
    "title": "Disclaimer",
    "url": "https://lawyerbano.com/disclaimer/"
  },
  {
    "title": "Intellectual property & copyright",
    "url": "https://lawyerbano.com/intellectual-property-and-copyright/"
  },
  {
    "title": "Account & acceptable use",
    "url": "https://lawyerbano.com/user-account-and-acceptable-use/"
  },
  {
    "title": "Shipping & delivery",
    "url": "https://lawyerbano.com/shipping-and-delivery/"
  },
  {
    "title": "Subscriptions & auto-renewal",
    "url": "https://lawyerbano.com/subscription-and-auto-renewal/"
  },
  {
    "title": "Certificates & assessment",
    "url": "https://lawyerbano.com/certificate-and-assessment/"
  },
  {
    "title": "Instructors & third-party services",
    "url": "https://lawyerbano.com/instructor-and-third-party-services/"
  },
  {
    "title": "Accessibility & technical support",
    "url": "https://lawyerbano.com/accessibility-and-technical-support/"
  }
] as const;
