export const learningOptions = [
  { title: "A focused brief", label: "Choose a course", value: "One course", note: "Start with the question on your desk.", details: ["Explore published course outlines", "Review the faculty and batch", "Check the listed fee before enrolling"], action: "Explore courses", path: "/courses", primary: false },
  { title: "Your next area of practice", label: "Learn with purpose", value: "Your choice", note: "Choose the depth your practice needs.", details: ["Compare subjects on the platform", "Choose a course and its batch", "One-time, course-specific purchase"], action: "Find your course", path: "/courses", primary: true },
  { title: "A shared question", label: "For colleagues", value: "Let’s talk", note: "Discuss what your practice wants to learn.", details: ["Tell us the area of law", "Describe your learning requirements", "Ask about current course options"], action: "Contact us", path: "/contact", primary: false },
] as const;
