# Translations of the portal

`ja.json` holds the Japanese texts by their English text. A text that is missing is shown in English; `catalogue.test.ts`
fails when a translated page says something that is not here, or something here is said nowhere.

**Add or change a text.** Write `t("English text")` where it is rendered, never where a module is loaded; `{name}` stands
for a value: `t("Open {app}", { app: app.name })`. Never build a sentence from parts: one text for one thing, another for
several. For an element inside a sentence use `parts()` (`../i18nParts.tsx`). Run
`npx vitest run src/i18n`: it lists what `ja.json` lacks. **Translate another page:** wrap its texts, add it to
`TRANSLATED` in `catalogue.test.ts`. **Add a language:** a file here, `loadLanguage` in `../i18n.ts`, `LANGUAGES` in
`pages/Account.tsx`, `languages` in `internal/config/config.go`, the `LANGUAGES` of `keycloak/update_realm.py`, and the files below.

The same words are used in `internal/api/accept.ja.json` (the invitation page) and in the `messages_ja.properties` of
`keycloak/extensions` (there an apostrophe is written twice).

## Japanese

Polite form (です・ます). Buttons, menu entries and headings are short: 作成, 開く, 組織を作成. Sentences end with 。 and
there is no space between Japanese and Latin letters. Full-width （ ）, ： and 「 」; half-width digits. A person's address
form is あなた only where it is needed to tell whose. Long vowels are written out, as Keycloak's own pages do: ユーザー,
メンバー, ブラウザー, セキュリティー.

| English | Japanese | Not |
|---|---|---|
| organisation | 組織 | テナント |
| installation; operator | システム全体; 運用管理者 | インストール; オペレーター |
| owner, admin, billing, member | オーナー, 管理者, 請求担当, メンバー | |
| role; role collection | ロール; ロールコレクション | 役割 |
| permission; app access | 権限; アプリのアクセス権 | |
| app; workspace | アプリ; ワークスペース | |
| agent; service account | エージェント; サービスアカウント | |
| access review | アクセスレビュー | |
| request for approval: approve, refuse | 依頼: 承認, 拒否 | |
| invitation; sign-up link | 招待; 登録用リンク | |
| address name (slug) | アドレス名 | スラッグ |
| sign in, sign out | サインイン, サインアウト | ログイン |
| single sign-on; directory sync | シングルサインオン; ディレクトリ同期 | |
| identity provider: an organisation's; Matura's own | アイデンティティープロバイダー; 認証サーバー | |
| second factor | 2要素認証 | 二段階認証 |
| passkey; API key | パスキー; APIキー | |
| connect, disconnect (Google, GitHub) | 連携, 連携を解除 | 接続 |
| connected program (an outside MCP client); allow | 連携中のプログラム; 許可 | |
| revoke: an API key; an invitation or role | 失効させる; 取り消す | 削除 |
| remove (a member from an organisation) | 外す | 削除 |
| delete; deactivate | 削除; 無効にする | |
| suspended; pending deletion | 利用停止中; 削除待ち | |
| audit log; support access | 監査ログ; サポートアクセス | |
