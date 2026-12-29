import {
    RECIPE_IMPORT_EXAMPLE,
    RECIPE_IMPORT_SCHEMA,
    recipeImportExampleText,
    recipeImportSchemaText,
} from "../recipeImport.js";

describe("recipe import document", () => {
    it("keeps the displayed schema and example in sync with their objects", () => {
        expect(JSON.parse(recipeImportSchemaText)).toEqual(RECIPE_IMPORT_SCHEMA);
        expect(JSON.parse(recipeImportExampleText)).toEqual(
            RECIPE_IMPORT_EXAMPLE,
        );
    });

    it("declares the recipe and ingredient contract used by the server", () => {
        expect(RECIPE_IMPORT_SCHEMA.required).toEqual(["recipes"]);
        expect(RECIPE_IMPORT_SCHEMA.additionalProperties).toBe(false);

        const recipeSchema =
            RECIPE_IMPORT_SCHEMA.properties.recipes.items;
        const ingredientSchema =
            recipeSchema.properties.ingredients.items;
        expect(ingredientSchema.required).toEqual(["name"]);
        expect(ingredientSchema.properties.unit.enum).toEqual([
            "mg",
            "g",
            "kg",
            "ml",
            "l",
            "pcs",
        ]);
        expect(ingredientSchema.properties.non_metric_unit.enum).toEqual([
            "teaspoon",
            "tablespoon",
            "cup",
        ]);
    });

    it("provides examples that satisfy the schema's pairing rules", () => {
        expect(RECIPE_IMPORT_EXAMPLE.recipes.length).toBeGreaterThan(0);

        for (const recipe of RECIPE_IMPORT_EXAMPLE.recipes) {
            expect(typeof recipe.title).toBe("string");
            expect(recipe.title.length).toBeGreaterThan(0);

            for (const ingredient of recipe.ingredients || []) {
                expect(typeof ingredient.name).toBe("string");
                expect(ingredient.name.length).toBeGreaterThan(0);
                expect(ingredient.amount !== undefined).toBe(
                    ingredient.unit !== undefined,
                );
                expect(ingredient.non_metric_amount !== undefined).toBe(
                    ingredient.non_metric_unit !== undefined,
                );

                if (ingredient.unit !== undefined) {
                    expect(
                        RECIPE_IMPORT_SCHEMA.properties.recipes.items.properties
                            .ingredients.items.properties.unit.enum,
                    ).toContain(ingredient.unit);
                }
                if (ingredient.non_metric_unit !== undefined) {
                    expect(
                        RECIPE_IMPORT_SCHEMA.properties.recipes.items.properties
                            .ingredients.items.properties.non_metric_unit.enum,
                    ).toContain(ingredient.non_metric_unit);
                }
            }
        }
    });
});
