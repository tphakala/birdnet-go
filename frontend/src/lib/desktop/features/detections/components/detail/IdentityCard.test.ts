import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render } from '@testing-library/svelte';
import IdentityCard from './IdentityCard.svelte';
import type { ImageAttribution } from '$lib/types/detection.types';
import type { DetectionDetailData } from './detailTypes';

vi.mock('$lib/desktop/components/data/ConfidenceCircle.svelte');
vi.mock('$lib/desktop/components/ui/VerificationBadges.svelte');
vi.mock('$lib/desktop/features/dashboard/components/SourceBadge.svelte');

const detection: DetectionDetailData = {
  id: 7,
  date: '2026-11-13',
  time: '23:27:37',
  beginTime: '2026-11-13T23:27:29+02:00',
  endTime: '2026-11-13T23:27:56+02:00',
  speciesCode: 'dog',
  scientificName: 'Canis familiaris',
  commonName: 'Dog',
  confidence: 0.77,
  verified: 'correct',
  locked: false,
};

function credit(authorName: string, licenseName: string, licenseURL = '') {
  const imageAttribution: ImageAttribution = {
    authorName,
    authorURL: '',
    licenseName,
    licenseURL,
    sourceProvider: 'wikipedia',
  };
  const { container } = render(IdentityCard, {
    props: {
      detection,
      displayName: 'Dog',
      imageAttribution,
      predictionCount: 0,
      onShowPredictions: vi.fn(),
    },
  });
  return container.querySelector('.dd-identity-credit');
}

describe('IdentityCard photo credit', () => {
  afterEach(() => cleanup());

  it('shows no credit when the provider knows neither author nor licence', () => {
    expect(credit('Unknown', 'Unknown')).toBeNull();
  });

  it('leaves out an unknown licence and its separator', () => {
    expect(credit('Jane Doe', 'Unknown')?.textContent.trim()).toBe('Jane Doe');
  });

  it('links the licence only to a web address', () => {
    expect(credit('Jane Doe', 'CC BY 4.0', 'javascript:alert(1)')?.querySelector('a')).toBeNull();
    cleanup();
    expect(
      credit('Jane Doe', 'CC BY 4.0', 'https://creativecommons.org/licenses/by/4.0/')
        ?.querySelector('a')
        ?.getAttribute('href')
    ).toBe('https://creativecommons.org/licenses/by/4.0/');
  });
});

describe('IdentityCard species reference links', () => {
  afterEach(() => cleanup());

  function references(commonName: string, displayName = commonName) {
    const { container } = render(IdentityCard, {
      props: {
        detection: { ...detection, commonName },
        displayName,
        predictionCount: 0,
        onShowPredictions: vi.fn(),
      },
    });
    return container.querySelectorAll<HTMLAnchorElement>('.dd-identity-reference');
  }

  it('links to the All About Birds guide and the Wikipedia article', () => {
    const links = references('Gray Catbird');
    expect(links).toHaveLength(2);
    expect(links[0].getAttribute('href')).toBe(
      'https://www.allaboutbirds.org/guide/Gray_Catbird/id'
    );
    expect(links[1].getAttribute('href')).toBe('https://en.wikipedia.org/wiki/Gray_Catbird');
    links.forEach(link => {
      expect(link).toHaveAttribute('target', '_blank');
      expect(link).toHaveAttribute('rel', 'noopener noreferrer');
    });
  });

  // A blank common name would build a guide URL for a page that does not exist,
  // so the links are omitted rather than rendered broken.
  it('omits both links when the detection has no common name', () => {
    expect(references('   ', 'Dumetella carolinensis')).toHaveLength(0);
  });
});
