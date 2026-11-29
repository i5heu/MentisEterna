// Mobile layout (767px breakpoint): drawer, hamburger, close button.

import { createNote } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "mobile",
    async run(ctx) {
        const page = await ctx.openPage({ width: 375, height: 700 });

        await ctx.test("narrow viewport switches to the mobile layout", async () => {
            const mobile = await page.evaluate(() =>
                document.querySelector(".layout")?.classList.contains("mobile"),
            );
            assert(mobile, ".layout.mobile class missing at 375px");
        });

        await ctx.test("hamburger opens the sidebar drawer with a note open", async () => {
            const title = ctx.u("mobile-note");
            await createNote(page, { title, body: "mobile body" });
            await page.evaluate(() => {
                document.querySelector("button.mobile-back-btn")?.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => document.querySelector(".layout")?.classList.contains("sidebar-open"),
                    ),
                { msg: "sidebar-open class missing after hamburger click" },
            );
        });

        await ctx.test("✕ closes the drawer", async () => {
            await page.evaluate(() => {
                document.querySelector("button.sidebar-close-btn")?.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => !document.querySelector(".layout")?.classList.contains("sidebar-open"),
                    ),
                { msg: "drawer did not close" },
            );
        });

        await ctx.test("thread sidebar is hidden on mobile", async () => {
            const hidden = await page.evaluate(() => {
                const el = document.querySelector(".thread-sidebar");
                return !el || getComputedStyle(el).display === "none";
            });
            assert(hidden, "thread sidebar should be hidden on mobile");
        });
    },
};
