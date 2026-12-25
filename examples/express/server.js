// SPDX-License-Identifier: Apache-2.0
import { createSignIn } from "@matura/sdk/signin";
import { notesApp } from "./app.js";

const signIn = createSignIn.fromEnv({ afterSignIn: "/notes" }); // stops here when a setting is missing or unsafe
const { PORT: port = "6014", HOST: host = "localhost" } = process.env;

const server = notesApp(signIn).listen(Number(port), host, (err) => {
  if (err) throw err;
  console.log(`Notes listens on ${host}:${port}; open ${process.env.MATURA_APP_URL}`);
});
for (const signal of ["SIGINT", "SIGTERM"]) process.on(signal, () => server.close(() => process.exit()));
