"use client";

import { useEffect } from "react";
import { useRouter } from "next/navigation";
import { useAuthStore } from "@multica/core/auth";
import { TwoFactorSection } from "@multica/views/settings";

export default function AccountSecurityPage() {
  const router = useRouter();
  const user = useAuthStore((s) => s.user);
  const loading = useAuthStore((s) => s.isLoading);

  useEffect(() => {
    if (!loading && !user) router.replace("/login?next=%2Faccount%2Fsecurity");
  }, [loading, user, router]);

  if (loading || !user) return null;
  return (
    <main className="mx-auto w-full max-w-2xl p-4 sm:p-8">
      <TwoFactorSection />
    </main>
  );
}
