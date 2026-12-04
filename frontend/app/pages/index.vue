<template>
  <div class="space-y-8">
    <section>
      <p class="text-xs font-bold uppercase tracking-widest text-primary mb-1">System Overview</p>
      <h2 class="text-3xl font-black tracking-tighter text-on-surface">Kinetic Console</h2>
    </section>

    <OrganismsMetricCardsGrid />

    <section class="grid grid-cols-1 lg:grid-cols-3 gap-6">
      <OrganismsThroughputChart class="lg:col-span-2" />
      <OrganismsComingSoonPanel
        title="Proxy Health"
        subtitle="Pool distribution"
        description="Health checks are not shipped yet; pool/proxy status will land here when they do."
      />
    </section>

    <section class="grid grid-cols-1 lg:grid-cols-3 gap-6">
      <OrganismsAgentsPanel class="lg:col-span-2" />
      <OrganismsQuickActions />
    </section>
  </div>
</template>
