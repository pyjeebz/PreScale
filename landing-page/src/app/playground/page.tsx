import type { Metadata } from "next";
import { Playground } from "@/components/playground/Playground";

const title = "PreScale playground: break the shop";
const description =
  "Pick a bug, let PreScale find the number of customers that breaks it, then fix the code and replay the same seed. It runs in your browser.";

export const metadata: Metadata = {
  title,
  description,
  alternates: { canonical: "/playground" },
  openGraph: {
    title,
    description,
    url: "/playground",
    images: [{ url: "/og.png", width: 1200, height: 630, alt: "1 request to 1,000." }],
    type: "website",
  },
};

export default function PlaygroundPage() {
  return <Playground />;
}
