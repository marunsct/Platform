// SPDX-License-Identifier: Apache-2.0
import type { NextConfig } from "next";

const config: NextConfig = {
  poweredByHeader: false,
  // else `next dev` writes an AGENTS.md here
  agentRules: false,
  experimental: { agentUpgrade: false },
  output: process.env.STANDALONE ? "standalone" : undefined, // for the image: Dockerfile
  images: { unoptimized: true }, // the app has none, and its image leaves out the library that resizes them
};

export default config;
