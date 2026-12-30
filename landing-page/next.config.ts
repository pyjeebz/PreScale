import type { NextConfig } from "next";

const nextConfig: NextConfig = {
  reactStrictMode: true,
  output: "export", // plain files; site/deploy.sh publishes them
};

export default nextConfig;
