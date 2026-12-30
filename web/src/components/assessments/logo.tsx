import Image from "next/image";

export function AssessmentLogo({ white = false, priority = false }: { white?: boolean; priority?: boolean }) {
  return <Image src={white ? "/lawyerbano-logo-white.png" : "/lawyerbano-logo.png"} alt="LawyerBano" width={white ? 765 : 753} height={white ? 188 : 182} priority={priority} />;
}
