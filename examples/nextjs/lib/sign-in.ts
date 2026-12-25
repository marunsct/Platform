// SPDX-License-Identifier: Apache-2.0
import { headers } from "next/headers";
import { redirect } from "next/navigation";
import { NextResponse } from "next/server";
import { createSignIn } from "@matura/sdk/signin";

export const signIn = createSignIn.fromEnv({ afterSignIn: "/notes", next: { headers, redirect, NextResponse } });
