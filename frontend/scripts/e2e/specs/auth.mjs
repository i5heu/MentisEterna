// Login flow: bad password error, good password → passkey prompt → skip.

export default {
    name: "auth",
    async run(ctx) {
        const raw = await ctx.openRaw();
        const p = raw.page;

        await ctx.test("password form opens from the collapsed details", async () => {
            await p.goto(ctx.baseUrl, { waitUntil: "networkidle2" });
            await p.waitForSelector("div.login-wrap", { timeout: 15000 });
            await p.waitForSelector("summary.password-toggle");
            await p.click("summary.password-toggle");
            await p.waitForFunction(
                () => {
                    const inp = document.querySelector("form input");
                    return inp && inp.offsetParent !== null;
                },
                { timeout: 5000 },
            );
            const n = await p.evaluate(() => document.querySelectorAll("form input").length);
            if (n < 2) throw new Error(`expected 2 login inputs, found ${n}`);
        });

        await ctx.test("wrong password shows inline error", async () => {
            const inputs = await p.$$("form input");
            await inputs[0].type("admin");
            await inputs[1].type("definitely-not-the-password");
            await p.click("form button[type=submit]");
            await p.waitForSelector("p.error", { timeout: 15000 });
        });

        await ctx.test("correct password reaches the passkey prompt", async () => {
            const inputs = await p.$$("form input");
            await inputs[1].click();
            await p.keyboard.down("Control");
            await p.keyboard.press("KeyA");
            await p.keyboard.up("Control");
            await inputs[1].type(ctx.adminPassword);
            await p.click("form button[type=submit]");
            await p.waitForSelector("div.register-passkey", { timeout: 15000 });
            await p.waitForSelector(".skip-btn", { timeout: 15000 });
        });

        await ctx.test("skipping the passkey lands in the notes view", async () => {
            await p.click(".skip-btn");
            await p.waitForSelector(".layout", { timeout: 15000 });
        });

        await ctx.test("session persists across reload (no login screen)", async () => {
            await p.reload({ waitUntil: "networkidle2" });
            await p.waitForSelector(".layout", { timeout: 15000 });
        });
    },
};
