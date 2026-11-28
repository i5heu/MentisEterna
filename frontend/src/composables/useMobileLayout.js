import { onMounted, onUnmounted, ref } from "vue";

// Mobile layout detection + the mobile sidebar drawer state.
// Matches the same 767px breakpoint as the CSS media queries.
export function useMobileLayout() {
    const isMobile = ref(false);
    const mobileSidebarOpen = ref(false);

    let mobileMQ = null;
    let onMobileChange = null;

    function openMobileSidebar() {
        mobileSidebarOpen.value = true;
    }

    function closeMobileSidebar() {
        mobileSidebarOpen.value = false;
    }

    onMounted(() => {
        mobileMQ = window.matchMedia("(max-width: 767px)");
        onMobileChange = (e) => {
            isMobile.value = e.matches;
            if (!e.matches) mobileSidebarOpen.value = false;
        };
        onMobileChange(mobileMQ);
        mobileMQ.addEventListener("change", onMobileChange);
    });

    onUnmounted(() => {
        if (mobileMQ && onMobileChange) {
            mobileMQ.removeEventListener("change", onMobileChange);
        }
    });

    return { isMobile, mobileSidebarOpen, openMobileSidebar, closeMobileSidebar };
}
