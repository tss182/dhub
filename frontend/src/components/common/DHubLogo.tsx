import React, { useId } from 'react';

interface DHubLogoProps {
  size?: number;
  variant?: 'icon' | 'badge' | 'full' | 'compact';
  animated?: boolean;
  className?: string;
  showSubtitle?: boolean;
  bgCutoutColor?: string;
}

const CYLINDER_MIDDLE_PATH =
  'M 354 338 A 8 8 0 0 1 370 338 A 142 40 0 0 0 654 338 A 8 8 0 0 1 670 338 L 670 416 A 158 54 0 0 1 354 416 Z';
const CYLINDER_BOTTOM_PATH =
  'M 354 458 A 8 8 0 0 1 370 458 A 142 40 0 0 0 654 458 A 8 8 0 0 1 670 458 L 670 536 A 158 54 0 0 1 354 536 Z';

/**
 * DHubLogo - PiHub-inspired Hub Network & Layered Database Icon with DHub Wordmark
 */
export const DHubLogo: React.FC<DHubLogoProps> = ({
  size = 24,
  variant = 'icon',
  animated = false,
  className = '',
  showSubtitle = false,
  bgCutoutColor: _bgCutoutColor = '#14151a',
}) => {
  const rawId = useId();
  const uid = `dhub-${rawId.replace(/[^a-zA-Z0-9_-]/g, '')}`;
  const bgGradId = `${uid}-bg`;
  const borderGradId = `${uid}-border`;
  const markGradId = `${uid}-mark`;

  const showBadge = variant === 'badge' || variant === 'full' || variant === 'compact';

  const renderLogoMark = (paint: string, nodeColor: string) => (
    <g>
      {/* Hub Network Radiating Lines & Nodes */}
      <g stroke={nodeColor} strokeOpacity="0.24" strokeWidth="8" strokeLinecap="round">
        <line x1="392" y1="286" x2="331" y2="233" />
        <line x1="342" y1="364" x2="253" y2="323" />
        <line x1="322" y1="490" x2="204" y2="490" />
        <line x1="632" y1="286" x2="693" y2="233" />
        <line x1="682" y1="364" x2="771" y2="323" />
        <line x1="702" y1="490" x2="820" y2="490" />
        <line x1="512" y1="758" x2="512" y2="826" />
      </g>
      <g fill={nodeColor}>
        <circle cx="314" cy="218" r="22" fillOpacity="0.18" />
        <circle cx="314" cy="218" r="12" fillOpacity="0.32" />
        <circle cx="234" cy="314" r="20" fillOpacity="0.18" />
        <circle cx="234" cy="314" r="11" fillOpacity="0.32" />
        <circle cx="174" cy="490" r="28" fillOpacity="0.18" />
        <circle cx="174" cy="490" r="16" fillOpacity="0.34" />

        <circle cx="710" cy="218" r="22" fillOpacity="0.18" />
        <circle cx="710" cy="218" r="12" fillOpacity="0.32" />
        <circle cx="790" cy="314" r="20" fillOpacity="0.18" />
        <circle cx="790" cy="314" r="11" fillOpacity="0.32" />
        <circle cx="850" cy="490" r="28" fillOpacity="0.18" />
        <circle cx="850" cy="490" r="16" fillOpacity="0.34" />

        <circle cx="512" cy="856" r="28" fillOpacity="0.18" />
        <circle cx="512" cy="856" r="16" fillOpacity="0.34" />
      </g>

      {/* Centered 3-Tier Database Cylinder */}
      <ellipse cx="512" cy="296" rx="158" ry="54" fill={paint} />
      <path d={CYLINDER_MIDDLE_PATH} fill={paint} fillOpacity="0.93" />
      <path d={CYLINDER_BOTTOM_PATH} fill={paint} fillOpacity="0.84" />

      {/* DHub Wordmark */}
      <text
        x="512"
        y="734"
        textAnchor="middle"
        fill={paint}
        fontFamily="Inter, -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif"
        fontSize="146"
        fontWeight="800"
        letterSpacing="4"
      >
        DHub
      </text>
    </g>
  );

  const iconSvg = showBadge ? (
    <svg
      width={size}
      height={size}
      viewBox="0 0 1024 1024"
      fill="none"
      xmlns="http://www.w3.org/2000/svg"
      className={`shrink-0 transition-transform duration-200 hover:scale-105 ${animated ? 'animate-pulse' : ''}`}
    >
      <defs>
        <linearGradient id={bgGradId} x1="0%" y1="0%" x2="100%" y2="100%">
          <stop offset="0%" stopColor="#2268c5" />
          <stop offset="100%" stopColor="#1e5db3" />
        </linearGradient>
        <linearGradient id={borderGradId} x1="0%" y1="0%" x2="100%" y2="100%">
          <stop offset="0%" stopColor="#ffffff" stopOpacity="0.18" />
          <stop offset="50%" stopColor="#ffffff" stopOpacity="0.06" />
          <stop offset="100%" stopColor="#ffffff" stopOpacity="0.02" />
        </linearGradient>
        <linearGradient
          id={markGradId}
          gradientUnits="userSpaceOnUse"
          x1="300"
          y1="220"
          x2="720"
          y2="760"
        >
          <stop offset="0%" stopColor="#ffffff" />
          <stop offset="65%" stopColor="#f8fafc" />
          <stop offset="100%" stopColor="#e2e8f0" />
        </linearGradient>
      </defs>

      {/* Dimensional Squircle Base Frame */}
      <rect x="32" y="32" width="960" height="960" rx="228" fill={`url(#${bgGradId})`} />
      <rect
        x="38"
        y="38"
        width="948"
        height="948"
        rx="222"
        stroke={`url(#${borderGradId})`}
        strokeWidth="10"
        fill="none"
      />

      {/* Centered Logo Mark */}
      {renderLogoMark(`url(#${markGradId})`, '#ffffff')}
    </svg>
  ) : (
    <svg
      width={size}
      height={size}
      viewBox="124 120 784 784"
      fill="none"
      xmlns="http://www.w3.org/2000/svg"
      className={`shrink-0 text-zinc-100 transition-transform duration-200 hover:scale-105 ${animated ? 'animate-pulse' : ''}`}
    >
      {renderLogoMark('currentColor', 'currentColor')}
    </svg>
  );

  if (variant === 'icon' || variant === 'badge') {
    return <div className={`inline-flex items-center justify-center ${className}`}>{iconSvg}</div>;
  }

  return (
    <div className={`inline-flex items-center gap-2.5 ${className}`}>
      {iconSvg}
      <div className="flex flex-col">
        <div className="flex items-center tracking-tight leading-none">
          <span className="font-black text-zinc-100 text-base tracking-wide">
            D
          </span>
          <span className="font-bold text-zinc-300 text-base tracking-wide">Hub</span>
        </div>
        {showSubtitle && (
          <span className="text-[9px] font-semibold text-zinc-400 tracking-widest uppercase mt-0.5">
            Database IDE
          </span>
        )}
      </div>
    </div>
  );
};

export default DHubLogo;
