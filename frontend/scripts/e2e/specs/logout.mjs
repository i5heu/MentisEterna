// Logout (runs last: it drops the default context's session).

import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "logout",
    async run(ctx) {
        const { page } = ctx;

        await ctx.test("⏻ Logout returns to the login view", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.includes("⚙"),
                );
                b.click();
            });
            await page.waitForSelector(".options-wrap", { timeout: 15000 });
            await page.evaluate(() => {
                const b = document.querySelector("button.logout-btn");
                b.click();
            });
            await assertEventually(
                async () => page.evaluate(() => !!document.querySelector(".login-wrap")),
                { msg: "login view did not appear after logout" },
            );
            const layout = await page.evaluate(() => !!document.querySelector(".layout"));
            assert(!layout, "notes view still rendered after logout");
        });
    },
};
